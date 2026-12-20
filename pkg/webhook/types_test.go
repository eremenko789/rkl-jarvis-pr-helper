package webhook

import (
	"encoding/json"
	"testing"
)

func TestDisplayName_WithTitle(t *testing.T) {
	pr := PullRequest{Number: 1, Title: "Add feature"}
	if got := pr.DisplayName(); got != "Add feature" {
		t.Fatalf("DisplayName() = %q, want %q", got, "Add feature")
	}
}

func TestDisplayName_EmptyTitle(t *testing.T) {
	pr := PullRequest{Number: 1, Title: ""}
	if got := pr.DisplayName(); got != "PR" {
		t.Fatalf("DisplayName() = %q, want %q", got, "PR")
	}
}

func TestPullRequest_UnmarshalBaseHead(t *testing.T) {
	raw := []byte(`{"number":4,"title":"t","base":{"ref":"main","sha":"abc"},"head":{"ref":"feature","sha":"def"}}`)
	var pr PullRequest
	if err := json.Unmarshal(raw, &pr); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if pr.Base.Ref != "main" || pr.Base.SHA != "abc" {
		t.Fatalf("base = %+v", pr.Base)
	}
	if pr.Head.Ref != "feature" || pr.Head.SHA != "def" {
		t.Fatalf("head = %+v", pr.Head)
	}
}

func TestPushEventUnmarshalAndEnvelope(t *testing.T) {
	raw := []byte(`{"ref":"refs/heads/rc","before":"a","after":"b","repository":{"id":1,"name":"r","full_name":"o/r","html_url":"u"},"sender":{"id":2,"login":"l","full_name":"F"},"timestamp":"2020-01-01T00:00:00Z","unknown":1}`)
	var evt PushEvent
	if err := json.Unmarshal(raw, &evt); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if evt.Ref != "refs/heads/rc" || evt.Before != "a" || evt.After != "b" || evt.Repository.FullName != "o/r" || evt.Repository.HTMLURL != "u" || evt.Sender.Login != "l" || evt.Sender.FullName != "F" {
		t.Fatalf("push event = %+v", evt)
	}
	if !evt.Timestamp.IsZero() || evt.DeliveryID != "" {
		t.Fatalf("internal fields must not be decoded: %+v", evt)
	}
	envelope := NewPushEvent(evt)
	if envelope.Type != EventTypePush || envelope.Push == nil || envelope.PullRequest != nil || envelope.Push.Ref != evt.Ref {
		t.Fatalf("push envelope = %+v", envelope)
	}
	pre := NewPullRequestEvent(PullRequestEvent{Action: "opened"})
	if pre.Type != EventTypePullRequest || pre.PullRequest == nil || pre.Push != nil {
		t.Fatalf("pr envelope = %+v", pre)
	}
}
