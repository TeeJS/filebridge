package engine

import (
	"strings"
	"time"
	"unicode"

	"github.com/TeeJS/filebridge/v3/internal/browserworker"
	"github.com/TeeJS/filebridge/v3/internal/pathguard"
	"golang.org/x/text/unicode/norm"
)

// Rebuild the rule's path independently. A worker-supplied safe path is still
// refused if it does not equal this exact approved rule expansion.
func resolvedWebFolder(plan webPlan, event browserworker.Event) (string, error) {
	date := event.IssueDate
	if date == "" {
		date = plan.IssueDate
	}
	if date == "" {
		date = plan.RunDate
	}
	parsed, err := time.Parse("2006-01-02", date)
	if err != nil {
		return "", fail("unavailable", "The item has an invalid issue date.")
	}
	collection := ""
	if strings.TrimSpace(event.Collection) != "" {
		collection = webSegment(event.Collection)
	}
	replacements := map[string]string{"site": webSegment(plan.Rule.Name), "item": webSegment(event.Name), "collection": collection, "yyyy": parsed.Format("2006"), "mm": parsed.Format("01"), "dd": parsed.Format("02")}
	parts := []string{}
	for _, raw := range strings.Split(plan.Rule.PathPattern, "/") {
		filled := raw
		for key, value := range replacements {
			filled = strings.ReplaceAll(filled, "{"+key+"}", value)
		}
		if strings.ContainsAny(filled, "{}") {
			return "", fail("unavailable", "The rule uses an unsupported folder placeholder.")
		}
		if strings.TrimSpace(filled) == "" && strings.Contains(raw, "{collection}") {
			continue
		}
		parts = append(parts, webSegment(filled))
	}
	folder := strings.Join(parts, "/")
	if pathguard.Relative(folder) != nil || folder != event.RelativeFolder {
		return "", fail("unavailable", "The worker item folder does not match the approved rule.")
	}
	return folder, nil
}
func webSegment(value string) string {
	value = norm.NFC.String(value)
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune("<>:\"/\\|?*", r) {
			return ' '
		}
		return r
	}, value)
	value = strings.Join(strings.FieldsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' }), " ")
	points := []rune(value)
	if len(points) > 150 {
		value = string(points[:150])
	}
	value = strings.TrimRight(value, ". ")
	if value == "" {
		return "_"
	}
	base, _, _ := strings.Cut(value, ".")
	// Relative checks Windows reserved names and FileBridge's private namespace.
	if (base != "" && pathguard.Relative(base) != nil) || strings.HasPrefix(strings.ToLower(value), ".filebridge3-") {
		value = "_" + value
	}
	return value
}
