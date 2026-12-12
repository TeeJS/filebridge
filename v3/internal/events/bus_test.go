package events

import "testing"

func TestSlowSubscriberReceivesResyncAfterOverflow(t *testing.T) {
	var bus Bus
	stream, stop := bus.Subscribe()
	defer stop()
	for i := 0; i < 20; i++ {
		bus.Publish(Change{Kind: "job", ID: "opaque", JobID: "private-job"})
	}
	found := false
	for {
		select {
		case value := <-stream:
			if value.Kind == "resync" {
				found = true
				if value.ID != "" || value.JobID != "" {
					t.Fatal("resync exposed a dropped private identifier")
				}
			}
		default:
			if !found {
				t.Fatal("overflow was silently discarded")
			}
			return
		}
	}
}
