package model

import (
	"strings"
	"testing"
	"time"
)

func TestUnavailableRootsAndCapabilityRedaction(t *testing.T) {
	job := JobDraft{Name: "Pilot", Provider: "drive", SourceURL: "https://drive.google.com/drive/folders/secret_folder_id?resourcekey=secret", DestinationRootID: "pilot", RelativeDestination: "models"}
	job.Defaults("UTC")
	if fields := job.Validate([]Root{{ID: "pilot"}}); fields["destinationRootId"] == "" {
		t.Fatal("zero-value/unavailable root accepted")
	}
	if fields := job.Validate([]Root{{ID: "pilot", Available: true}}); len(fields) != 0 {
		t.Fatalf("valid job refused: %v", fields)
	}
	redacted := RedactURL(job.SourceURL)
	if strings.Contains(redacted, "secret") {
		t.Fatalf("capability leaked: %s", redacted)
	}
	if job.Compare.Content || !job.Compare.Time || !job.Compare.Size {
		t.Fatal("new Drive job should use time/size without rehashing unchanged files")
	}
}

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
func TestCleanFolder(t *testing.T) {
	for raw, want := range map[string]string{
		"Models/Jawa":                "Models/Jawa",
		`Models\Jawa\{yyyy}-{mm}`:    "Models/Jawa/{yyyy}-{mm}",
		` Z:\Stardom\3D Models\ `:    "Stardom/3D Models",
		"/Models/":                   "Models",
		`\\megaplex\homedirs\Models`: "//megaplex/homedirs/Models",
		"":                           "",
		`Z:\`:                        "",
	} {
		if got := CleanFolder(raw); got != want {
			t.Errorf("CleanFolder(%q) = %q, want %q", raw, got, want)
		}
		if got := CleanFolder(CleanFolder(raw)); got != want {
			t.Errorf("CleanFolder is not stable for %q: %q", raw, got)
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
