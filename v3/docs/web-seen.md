# Reviewing fetched web items

The owner can inspect a web job's fetched-item history and forget selected entries. This reads encrypted bookkeeping only: no site, browser profile, spool or destination is consulted. The view shows item ID, issue period, completing run and completion time. Item IDs are displayed as text rather than opened as links. It omits per-file paths, checksums and rule details. Scoped agents have neither read nor write access to this view, and no MCP ledger tool exists.

In Jobs, open the web job's More menu and choose **Fetched items**. Select up to 50 entries on the displayed page, choose **Forget selected…**, read the future-download warning and confirm explicitly. **Go back** preserves the selection and history; **Refresh** reads the latest context and clears the selection. A confirmation keeps one stable request ID and the original selected versions for a safe lost-response retry. Idle application updates refresh the view without hiding the current metadata; selected records remain frozen for owner review and the backend refuses stale versions.

The view is for the job's **current source, destination, filters and explicit issue period**. Changing one of these creates a different context; old contexts remain retained, and returning to the old configuration selects them again. Selector-only fixes keep the context. Re-enrolling a destination at the same configured path also keeps it: an empty replacement destination does not silently authorize downloading everything again. Review this history before enabling work against a replacement tree.

Forgetting changes no destination files and dispatches no work. A future fresh preview may include those items again. **Enabled autonomous jobs may download them during a later normal run.** Approval-required jobs still need approval. The operation keeps the saved job policy, revision, enabled state, schedule and completed-run history. It atomically makes every pending/approved preview for that job stale and drops its immutable plan. Already-applied previews still return their original run on retry.

Selected active entries become retained encrypted tombstones, with a separate owner/time/request audit containing the selected metadata. Only active `complete` entries feed worker seen lists or their capacity limits. A later completion advances the same record's version, so an old selection cannot forget a newer download of that item. Forgotten entries and audit history are retained; this is not a history-retention policy or disk-space cleanup feature. To act on a full active ledger, page through it and forget deliberate selections; no bulk reset is provided.

`GET /api/v1/jobs/{id}/seen?offset=0&limit=50` returns `jobId`, `jobRevision`, opaque `scope`, `items`, `total`, `offset` and `limit` (maximum 200). Each item has `id`, `version`, `itemId`, `issuePeriod`, `runId` and `completedAt`.

`POST /api/v1/jobs/{id}/seen/forget` requires the owner bearer and:

```json
{
  "expectedRevision": 1,
  "scope": "scope from the displayed page",
  "entries": [{"id": "selected record ID", "version": 1}],
  "requestId": "stable-forget-selection-001",
  "confirmForget": true
}
```

Select 1–50 distinct exact-version entries. A changed job/context, stale selection, active queued/running run or preview in flight is refused. The transaction either retires the whole selection and invalidates all outstanding previews, or leaves all entries and previews unchanged. Retry the same request ID with identical input after a lost response; it returns the original `{jobId,forgotten,stalePreviews,at,by}` receipt, even if a later run completed the item again. Reusing an ID for different input is refused. No file deletion, root enrollment or download approval can be supplied through this endpoint.
