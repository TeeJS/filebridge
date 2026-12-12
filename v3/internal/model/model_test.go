package model

import (
	"testing"
	"time"
)

func TestDriveLinksHaveNarrowShape(t *testing.T) {
	for _, source := range []string{"https://drive.google.com/drive/folders/abc_123?usp=sharing", "https://drive.google.com/drive/u/0/folders/abc_123", "https://drive.google.com/open?id=abc_123"} {
		if id, err := DriveFolderID(source); err != nil || id != "abc_123" {
			t.Fatalf("%s -> %s %v", source, id, err)
		}
	}
	for _, source := range []string{"https://drive.google.com.evil.test/drive/folders/abc_123", "https://user@drive.google.com/drive/folders/abc_123", "https://drive.google.com:444/drive/folders/abc_123", "https://drive.google.com/drive/folders/abc_123/unexpected", "http://drive.google.com/drive/folders/abc_123"} {
		if _, err := DriveFolderID(source); err == nil {
			t.Fatalf("accepted %s", source)
		}
	}
}
func TestLateIssueUsesIssueMonth(t *testing.T) {
	job := JobDraft{RelativeDestination: "Jawa Brothers/{yyyy}-{mm}", IssueMonth: "2026-11"}
	got, err := job.ResolveDestination(time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC))
	if err != nil || got != "Jawa Brothers/2026-11" {
		t.Fatalf("wrong issue folder: %s %v", got, err)
	}
	job.RelativeDestination = "../{yyyy}"
	if _, err := job.ResolveDestination(time.Now()); err == nil {
		t.Fatal("date resolution accepted traversal")
	}
}
func TestCronUsesDomOrDow(t *testing.T) {
	schedule, err := Cron(Schedule{Cron: "0 3 13 * MON", TimeZone: "America/Denver"})
	if err != nil {
		t.Fatal(err)
	}
	zone, _ := time.LoadLocation("America/Denver")
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, zone)
	want := time.Date(2026, 1, 5, 3, 0, 0, 0, zone)
	if got := schedule.Next(start); !got.Equal(want) {
		t.Fatalf("DOM/DOW must be OR: %v", got)
	}
}
