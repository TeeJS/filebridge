# Notifications

An owner can save one optional public HTTPS webhook in Settings, send a test and
disable it. The address is encrypted in state and never returned by the API.
Use a receiver that accepts generic JSON; no service-specific message adapter is
included. An empty `webhookUrl` disables delivery and cancels pending alerts.
Changing an address cancels earlier pending alerts, including when changing back.
A private revision fence still prevents old delivery if optional queue cleanup fails.

The engine sends alerts for pending approval, required sign-in and failed or
interrupted runs. Inbox and History remain authoritative. Resolved approval or
account alerts are skipped before sending. No alert can approve or start a job,
and delivery or optional queue failure does not change a job's result or authorization.
One sign-in problem can produce both an account alert and a run alert.

```json
{
  "schema": 1,
  "eventId": "stable-event-identifier",
  "kind": "run_failed",
  "instanceId": "installation-identifier",
  "occurredAt": "2026-12-12T12:00:00Z",
  "jobId": "job-identifier",
  "runId": "run-identifier",
  "message": "A job failed. Check History and Inbox."
}
```

Other kinds are `approval_required`, `sign_in_required`, `run_interrupted` and
`test`. Depending on the event, `proposalId` or `accountId` replaces or supplements
the job/run identifiers. Payloads exclude job/site names, paths, source links,
provider errors, credentials and the webhook address. Responses and transport
errors are never copied into an alert or an API error.
Treat every alert as a hint to check FileBridge. The JSON carries no authority or
signature; a receiver must never use it alone to approve a job or take another action.

Delivery uses HTTPS port 443, verifies TLS normally, pins public DNS addresses and
refuses mixed/private/reserved addresses, user information, fragments, proxies,
cookies and redirects. Local receivers are not supported in this slice. Each
request is limited to ten seconds. Only the configured address receives a POST;
incoming API headers are never forwarded. Disabling or replacing an address waits
for any current send to finish before returning.

When queuing succeeds, attention transitions and their alerts commit together. The optional queue keeps
at most 1000 pending alerts; saturation skips additional alerts while preserving
the underlying Inbox/work transition. Attempts are durable, retry at increasing
intervals, stop after five sends and expire after 24 hours. Approval alerts wait ten
seconds initially so an immediate owner Run action can resolve before delivery.
Each dispatch pass handles at most twenty due/expired rows; future attempts are
skipped before opening write transactions. Completed metadata is
bounded and pruned after seven days or when its retention limit is reached. There
is no delivery guarantee. A crash after receiver acceptance but before completion
commits can resend the same `eventId`; receivers should deduplicate it.

The owner-only `POST /api/v1/notifications/test` accepts `{}` and reports acceptance
by the receiver or a fixed actionable error. Its one-minute cooldown includes
failed attempts and survives restart. It sends no job action and creates no job.
Automated validation uses disposable state and injected local transports; no real
webhook or provider delivery is implied.
