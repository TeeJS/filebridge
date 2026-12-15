package engine

import (
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/TeeJS/filebridge/v3/internal/browserworker"
	"github.com/TeeJS/filebridge/v3/internal/pathguard"
	"golang.org/x/text/unicode/norm"
)

var webDeviceName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|conin\$|conout\$|com[1-9¹²³]|lpt[1-9¹²³])$`)

// Rebuild the rule's path independently. A worker-supplied safe path is still
// refused if it does not equal this exact approved rule expansion.
func resolvedWebFolder(plan webPlan, event browserworker.Event) (string, error) {
	name, sourceCollection := event.Name, event.Collection
	if event.RawName != "" {
		name = event.RawName
	}
	if event.RawCollection != "" {
		sourceCollection = event.RawCollection
	}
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
	if !webBlank(sourceCollection) {
		collection = webSegment(sourceCollection)
	}
	replacements := map[string]string{"site": webSegment(plan.Rule.Name), "item": webSegment(name), "collection": collection, "number": collectionNumber(plan.Rule.Listing.CollectionNumbers, event.CollectionID), "yyyy": parsed.Format("2006"), "mm": parsed.Format("01"), "dd": parsed.Format("02")}
	parts := []string{}
	for _, raw := range strings.Split(plan.Rule.PathPattern, "/") {
		filled := raw
		pairs := []string{}
		mask := []string{}
		for _, key := range []string{"site", "item", "collection", "number", "yyyy", "mm", "dd"} {
			pairs = append(pairs, "{"+key+"}", replacements[key])
			mask = append(mask, "{"+key+"}", "x")
		}
		if strings.ContainsAny(strings.NewReplacer(mask...).Replace(raw), "{}") {
			return "", fail("unavailable", "The rule uses an unsupported folder placeholder.")
		}
		filled = strings.NewReplacer(pairs...).Replace(raw)
		if webBlank(filled) && strings.Contains(raw, "{collection}") {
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
	value = webClip(value, 150, 240)
	value = strings.TrimRight(value, ". ")
	if value == "" {
		return "_"
	}
	base, _, _ := strings.Cut(value, ".")
	// Keep Windows device names and the private namespace out of provider paths.
	if webDeviceName.MatchString(strings.TrimSpace(base)) || strings.HasPrefix(strings.ToLower(value), ".filebridge3-") {
		value = "_" + strings.TrimRight(webClip(value, 149, 239), ". ")
	}
	if strings.HasSuffix(strings.ToLower(value), ".~fsync-old") || strings.HasSuffix(strings.ToLower(value), ".~fsync-dl") {
		value = webClip(value, 149, 239) + "_"
	}
	return value
}
func webBlank(value string) bool {
	return strings.TrimFunc(value, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' }) == ""
}
func webClip(value string, pointsLimit, bytesLimit int) string {
	points := []rune(value)
	if len(points) > pointsLimit {
		points = points[:pointsLimit]
	}
	value = string(points)
	for len(value) > bytesLimit {
		points = points[:len(points)-1]
		value = string(points)
	}
	return value
}
