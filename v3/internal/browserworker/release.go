package browserworker

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode"
)

// ReleaseItem releases only a successfully completed item's worker-owned spool.
// The engine calls this after publishing every selected file and committing seen.
// The worker derives file IDs from its own completed-item registry, never this ID.
func (c *Client) ReleaseItem(ctx context.Context, taskID, itemID string) error {
	if !taskIDPattern.MatchString(taskID) || !strings.HasPrefix(itemID, "/") || len(itemID) > maxItemIDBytes || strings.ContainsFunc(itemID, unicode.IsControl) {
		return requestError("The task or item identity is not valid.")
	}
	var out struct {
		OK bool `json:"ok"`
	}
	if err := c.call(ctx, 10*time.Second, http.MethodPost, "/v1/tasks/"+taskID+"/release", struct {
		ItemID string `json:"itemId"`
	}{itemID}, &out); err != nil {
		return err
	}
	if !out.OK {
		return protocolError("The browser worker did not confirm item release.")
	}
	return nil
}
