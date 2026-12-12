# Scheduler behavior

The engine's explicit Start runs scheduling independently of its single transfer executor. Importing packages, constructing an engine, and saving configuration start no timers. The local database/OS lock gives one owner for this installation; it does not coordinate separate databases or hosts. Imported jobs must remain disabled until their previous owner is paused and drained.

Each enabled, locally owned job has a durable cursor. Cursor advancement and an occurrence claim commit together before provider work. A crash resumes the same stable preview request; queue/apply is idempotent. Job revision, enabled state, ownership and pause are checked again after planning and at queueing. Dispatch and each file recheck job authority. An encrypted persistent internal identity is bound to the installation/job and independent of the management token. It cannot authenticate a bearer request or approve a proposal.

Interval schedules use elapsed minutes from their schedule anchor. Changing schedule fields resets the anchor; other job edits preserve interval alignment but invalidate old claims and account forward from the edit instant. Cron uses five fields and an explicit IANA zone. Missing spring-forward minutes are skipped; a repeated fall-back wall minute runs only on its first occurrence. The deduplication key contains local date/minute and zone, without an offset. Interval keys use the UTC instant.

The poll period is five seconds with ten seconds of on-time grace. After an outage/pause, `once` emits at most one overdue occurrence, preferring one inside the current grace window; `skip` advances without an old run. The cursor advances beyond the backlog instead of walking every missed run. Clock rollback never rewinds it. A long-running job or a current unexpired pending/approved preview suppresses a new scheduled attempt for that occurrence.

Approval-required jobs put one immutable proposal in Inbox and wait for the owner. Configured autonomous jobs apply the exact unchanged draft. Pause prevents new scheduled planning/queueing; already queued/running transfers retain their authorization. Owner manual runs remain available while schedules are paused or a job is disabled.

Transient planning failures retry the same request at most three times, thirty seconds apart. A sign-in failure stops immediately. Final planning failures become real terminal scheduled attempts in History/Inbox, with no fabricated file outcomes. Missing mounts fail safely and remain visible. Queued authorization still expires after thirty minutes; interrupted transfers never resume automatically.

Pure arithmetic tests cover DST, cron day-of-month/day-of-week, exact boundaries, long outages and overflow. Engine tests cover durable claim replay, owner approval, management-token rotation, disabled/foreign jobs, overlap, pause, missed policy, failure visibility and revision changes. These fixtures do not establish a live provider or Unraid deployment proof.
