package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type webRTFunc func(*http.Request) (*http.Response, error)

func (f webRTFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWebRunnerDomainAllowlistSSRFAndHTMLParsing(t *testing.T) {
	client := &http.Client{
		Transport: webRTFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
				Request:    r,
				Body: io.NopCloser(strings.NewReader(`
					<html>
						<head><title>DuckDB Docs</title><script>console.log("ignore")</script></head>
						<body>
							<h1>Overview</h1>
							<p>DuckDB is an in-process SQL OLAP database.</p>
						</body>
					</html>
				`)),
			}, nil
		}),
	}

	runner := NewWebRunner(WebConfig{
		AllowedDomains: []string{"duckdb.org"},
		AllowPrivateIP: true,
		MaxChars:       500,
	}, client)

	caller := CallerContext{InstanceID: "inst_web_01", AgentName: "web-researcher", Role: "editor", Permissions: []string{"editor", "web_reader"}}

	// 1. Allowed domain succeeds and extracts clean text.
	okEnv := runner.Fetch(context.Background(), caller, json.RawMessage(`{"url":"https://duckdb.org/docs/"}`))
	if !okEnv.OK {
		t.Fatalf("expected allowed URL to succeed, got %+v", okEnv.Error)
	}
	data := okEnv.Data.(map[string]any)
	if data["title"] != "DuckDB Docs" || !strings.Contains(data["content"].(string), "SQL OLAP database") || strings.Contains(data["content"].(string), "console.log") {
		t.Fatalf("unexpected extracted content: %+v", data)
	}

	// 2. Disallowed domain is blocked.
	blockedDomain := runner.Fetch(context.Background(), caller, json.RawMessage(`{"url":"https://example.com/"}`))
	if blockedDomain.OK || blockedDomain.Error.Code != ErrValidation {
		t.Fatalf("expected disallowed domain to fail validation, got %+v", blockedDomain)
	}

	// 3. Private / loopback IP is blocked when AllowPrivateIP is false.
	strictRunner := NewWebRunner(WebConfig{AllowPrivateIP: false}, nil)
	ssrfEnv := strictRunner.Fetch(context.Background(), caller, json.RawMessage(`{"url":"http://127.0.0.1:8090/healthz"}`))
	if ssrfEnv.OK || ssrfEnv.Error.Code != ErrValidation {
		t.Fatalf("expected loopback SSRF attempt to be blocked, got %+v", ssrfEnv)
	}

	// 4. Caller without web_reader permission is denied.
	noPerm := CallerContext{InstanceID: "inst_other", AgentName: "drafter", Role: "editor", Permissions: []string{"editor"}}
	denied := runner.Fetch(context.Background(), noPerm, json.RawMessage(`{"url":"https://duckdb.org/"}`))
	if denied.OK || denied.Error.Code != ErrForbiddenRole {
		t.Fatalf("expected FORBIDDEN_ROLE without web_reader, got %+v", denied)
	}
}

func TestWebRunnerSearchParsesResultsAndRespectsAllowlist(t *testing.T) {
	client := &http.Client{
		Transport: webRTFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
				Request:    r,
				Body: io.NopCloser(strings.NewReader(`
					<html><body>
						<div class="result">
							<a rel="nofollow" class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Ffinance.yahoo.com%2Fquote%2FINFY%2F&amp;rut=abc">Infosys Limited (INFY) - Yahoo Finance</a>
							<a class="result__snippet" href="#">Market Cap <b>49.0B</b> and 5-Year Return 43.77%.</a>
						</div>
						<div class="result">
							<a rel="nofollow" class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.com%2Finfy&amp;rut=def">Other Site</a>
							<a class="result__snippet" href="#">Should be filtered when allowlist excludes example.com.</a>
						</div>
					</body></html>
				`)),
			}, nil
		}),
	}

	caller := CallerContext{InstanceID: "inst_web_01", AgentName: "web-researcher", Role: "editor", Permissions: []string{"editor", "web_reader"}}

	// 1. Unfiltered search returns both parsed results with decoded uddg URLs and clean snippets.
	openRunner := NewWebRunner(WebConfig{SearchURL: "https://html.duckduckgo.com/html/", AllowPrivateIP: true}, client)
	env := openRunner.Search(context.Background(), caller, json.RawMessage(`{"query":"Infosys INFY stock","max_results":5}`))
	if !env.OK {
		t.Fatalf("Search failed: %+v", env.Error)
	}
	data := env.Data.(map[string]any)
	results := data["results"].([]webSearchResult)
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d: %+v", len(results), results)
	}
	if results[0].URL != "https://finance.yahoo.com/quote/INFY/" || !strings.Contains(results[0].Snippet, "49.0B") {
		t.Fatalf("unexpected first result: %+v", results[0])
	}

	// 2. Domain allowlist filters search results cleanly.
	scopedRunner := NewWebRunner(WebConfig{AllowedDomains: []string{"finance.yahoo.com"}, SearchURL: "https://html.duckduckgo.com/html/", AllowPrivateIP: true}, client)
	scopedEnv := scopedRunner.Search(context.Background(), caller, json.RawMessage(`{"query":"Infosys INFY stock"}`))
	if !scopedEnv.OK {
		t.Fatalf("scoped Search failed: %+v", scopedEnv.Error)
	}
	scopedResults := scopedEnv.Data.(map[string]any)["results"].([]webSearchResult)
	if len(scopedResults) != 1 || scopedResults[0].URL != "https://finance.yahoo.com/quote/INFY/" {
		t.Fatalf("expected only finance.yahoo.com result, got %+v", scopedResults)
	}
}
