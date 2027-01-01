package push

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDispatchWebhookSigning(t *testing.T) {
	t.Setenv("TEST_WEBHOOK_SECRET", "top-secret-hmac")

	var gotSig, gotDelivery, gotInst, gotThread string
	var gotBody []byte

	client := &http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			gotSig = r.Header.Get("X-AntOrc-Signature")
			gotDelivery = r.Header.Get("X-AntOrc-Delivery")
			gotInst = r.Header.Get("X-AntOrc-Instance")
			gotThread = r.Header.Get("X-AntOrc-Thread")
			gotBody, _ = io.ReadAll(r.Body)
			return &http.Response{
				StatusCode: http.StatusAccepted,
				Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
			}, nil
		}),
	}

	d := NewDispatcher(client)
	err := d.DispatchWebhook(context.Background(), "https://agent.example/hook", "env:TEST_WEBHOOK_SECRET", WakeupPayload{
		Event:       "agent.mention.created",
		DeliveryID:  "dlv_001",
		DocID:       "doc_demo_01",
		InstanceID:  "inst_sec_01",
		ThreadID:    "thr_blk_2",
		BlockID:     "blk_2",
		ContextMode: "DELTA",
		Trigger: WakeupTrigger{
			MentionID:      "mnt_001",
			FromInstanceID: "inst_drafter_01",
			Reason:         "Review retry loop",
			ExpectedAction: "REVIEW_OR_COMMENT",
			HopCount:       1,
		},
	})
	if err != nil {
		t.Fatalf("DispatchWebhook error: %v", err)
	}

	expectedSig := SignPayload("top-secret-hmac", gotBody)
	if gotSig != expectedSig {
		t.Fatalf("signature mismatch: got %q, want %q", gotSig, expectedSig)
	}
	if gotDelivery != "dlv_001" || gotInst != "inst_sec_01" || gotThread != "thr_blk_2" {
		t.Fatalf("unexpected correlation headers: deliv=%q inst=%q thr=%q", gotDelivery, gotInst, gotThread)
	}
}
