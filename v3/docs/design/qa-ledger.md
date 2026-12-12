# Jobs UI QA ledger

Compared the committed Jobs reference with the rebuilt UI in IAB at 1487×1058 and 390×844. All state was newly created disposable QA state; no live installation data was used.

| Point | Observed result |
| --- | --- |
| Dark rail and content hierarchy | 270px rail, blue selected Jobs row, dark main canvas and surface table follow the reference. |
| Brand and typography | Folder mark restored; 2.5rem desktop heading and enlarged job title restore the intended hierarchy. The hand-drawn reference's exact font rendering is not a product requirement. |
| Job actions | Preview, primary Run and More stay together; desktop table and mobile stacked card remain readable. |
| Responsive navigation | Five equal icon tabs fit the 390px viewport. Document scroll width is exactly 390px. |
| More menu | Pinned viewport menu extends outside the card; all Edit, Run history, Enable and Delete actions are visible without clipped scrolling. |
| Conditional attention/progress | Approval banner and run bar are absent because the QA installation has neither. No illustrative reference state is inserted. |
| Authentication | Reload signs out; callback success/error cards are visible while signed out and provide return-to-original-tab guidance. |

Copy differences are state-driven: `QA Drive draft`, `Google Drive · Disabled`, `pilot/QA/{yyyy}/{mm}`, `Manual`, `Never run`, and `Owner` replace the reference's sample subscriptions, completed run and Unraid label. Footer copy matches. This records the checked development slice; real provider, interactive login, active-run and approval-state QA remain release gates.

Credential controls were checked in IAB after the scope change: All jobs starts unchecked; name/scopes alone leave Create disabled; selecting a job enables Create; explicit All jobs disables job selection. The owner-Drive preview disclosure appears with propose scope. No credential was created. Reload discarded the form and signed out; the disposable QA server was stopped.

## Interactive controls and first site rule

Rechecked the reference and the latest Accounts render in IAB on 2026-12-12. The desktop viewport was 1280px wide. A loopback-only HTTP fixture was explicitly labelled as disposable and accepted no passwords; no real provider, paid content or VNC display was involved.

| Point | Observed result |
| --- | --- |
| Shell | The 270px dark rail, folder brand, selected blue Accounts row and large page heading preserve the reference hierarchy. |
| Surfaces | Account panels use the existing dark surfaces, subtle borders, spacing and readable muted details. |
| Actions | Finish is primary blue; Close is secondary and adjacent. The sign-in link stays visible above both. |
| Status | The first Finish remains Checking with amber guidance. Only the second fixture confirmation changes the account to Connected. |
| Fresh install | Add site rule opens an incomplete outline. Reserved google ID and incomplete fields are refused; a completed disposable fixture adds its account. |
| Recovery and closure | Reload clears authentication. After signing in again, Start replaces the lost lease; Close reports Sign-in required and the old viewer refuses access. |
| Responsive limitation | viewport.set returned successfully but actual innerWidth and document width stayed 1280px. No new mobile-layout claim is made for this slice; the earlier 390px navigation/menu evidence remains separate. |

Copy differences: the reference Jobs table is replaced by Accounts panels and the explicit `QA sign-in fixture` label. The fixture explains that no provider is contacted. Waiting guidance and the ephemeral browser-only expiry explain the next action. Public Google return copy now asks the owner to check Accounts; a query parameter alone never claims a verified connection. The fixture and engine processes were stopped, the temporary viewport override reset and the UI signed out after QA.

## Destination enrollment state

Checked Settings in IAB on 2026-12-12 against the same visual reference. The only enrolled destination was the ignored disposable `.local/destination` under the development checkout. The engine was stopped before the offline command and restarted afterward. No real destination, provider or installed 2.0.1 state was used.

| Point | Observed result |
| --- | --- |
| Navigation and hierarchy | Desktop retains the 270px rail and large Settings heading. The enrolled-state capture also shows the five-tab compact navigation. |
| Surfaces and spacing | Installation, Storage locations and Schedules retain the dark panels, subtle borders and consistent padding. |
| Unavailable state | Before enrollment, Storage locations displays the exact red instruction to stop the engine and run root-enroll. |
| Enrolled state | After explicit offline enrollment and restart, the same fixture path remains visible and the unavailable warning is absent. |
| Copy and privacy | No enrollment nonce, binding hash or generation is shown. The worker truthfully remains Not running. |
| Authentication and cleanup | Reload returns to the token sign-in screen. The temporary viewport override was reset and the QA server stopped. |

The enrolled screenshot is narrow and readable, but the viewport API reported inconsistent DOM dimensions during this check. It does not establish a new measured 390px responsive pass; earlier navigation/menu measurements remain the responsive evidence. This verifies owner-facing state only. Real mount failure, Docker/Unraid filesystem behavior and subscription downloads remain deployment gates.

## Notification Settings controls

Checked the rebuilt Settings panel in IAB on 2026-12-12 using the existing disposable installation and reviewed its visible render against the Jobs reference. The compact five-tab shell, blue selected Settings tab, dark panels, typography and button treatment remain consistent. The notification explanation and form fit the narrow visible panel; no new measured mobile-width claim is made.

The private literal address was refused without saving. An initial generic validation message referred to fields the view did not highlight; it was replaced and rechecked as direct public-HTTPS guidance. Saving a disposable localhost address cleared the input and displayed only the saved-address status, enabled Test and exposed Disable. Test returned a fixed delivery error because the public-address client refuses localhost before connecting. Disable returned to the empty state; a later sign-in confirmed no address remained saved and Test was disabled. No public webhook or provider was contacted, and no job action occurred.

Reload cleared authentication and the QA engine was stopped. Actual receiver acceptance, retry deduplication, replacement/disable serialization and queue limits are covered by injected-transport Go fixtures; this UI check does not claim delivery to a real service.

## Approval, active progress and cancellation

Checked Jobs, Inbox, run detail and History in IAB on 2026-12-12 at 1280×720 and a measured 390×844 viewport. Compared the Jobs reference and the latest desktop/mobile screenshots at native size with view_image. The runner created a new unique ignored state/destination for each pass, explicitly labelled `QA fixture · approval and cancellation` and `Disposable fixture only`. An injected source supplied three files without OAuth or network calls; the first completed and the second waited for Cancel. The fixture has no Google account, so its separate `Sign-in required` job status is expected.

| Point | Observed result |
| --- | --- |
| Shell and typography | The dark 270px desktop rail, folder mark, blue selected Jobs row and large heading retain the reference hierarchy. Five compact icon tabs fit the measured 390px viewport. |
| Approval attention | One pending proposal produces the amber Jobs banner and Inbox count. Review exposes exact source/destination, expiry, three file actions, zero replacements/deletions and adjacent Approve and run / Reject controls. |
| Live state | Approve and run opens the real running detail. Jobs clears the resolved approval attention and pins a RunBar showing one verified file, 1.6 KB of 4.0 MB and the second file currently downloading. |
| Progress correction | The first pass exposed the previous completed filename during the next download. The engine now commits the current path in its existing authority check before source.Open; published-file/byte counters remain unchanged until verification and publication. A blocked-source Go regression verifies this and cancellation retention. |
| Responsive correction | The first pass exposed an overhanging RunBar job name. The title now shrinks and ellipsizes with a full-name tooltip. At 390px, document scrollWidth is 390; the card spans x=12–378 and the title x=30.59–359.41, inside its padding. Current path is also ellipsized with a full tooltip; counts and Cancel stay readable. |
| Cancellation and history | Cancel removes the active bar. History and detail report Cancelled, exactly one downloaded 1.6 KB file and the kept-verified-files explanation. The unfinished second file and unattempted third file never appear as completed. |
| Authentication and cleanup | Reload returns to token sign-in. Temporary viewport overrides were reset, both QA tabs closed and each fixture server stopped. |

Above-the-fold copy differs from the reference only through actual fixture name, storage label, manual schedule, absent Google account and current approval/run state. No illustrative subscriptions, fake progress, new product claim or extra navigation was inserted. Existing copy-only footer and primary action labels are retained. The existing Windows directory-flush warning remains visible in cancelled detail; it accurately describes the local filesystem durability limitation.

This slice was faithfully verified against the accepted visual direction with no remaining material visual mismatch in the checked states. UI lint/typecheck/build and full engine/API race suites pass. Real Google/Patreon authentication/downloads and deployed filesystem/container behavior remain separate release gates; this fixture establishes UI workflow and current-file semantics only.

## Owner recovery acknowledgement

Checked Inbox and the recovery dialog in IAB on 2026-12-12 at 1280×720 and measured 390×844, then inspected the latest desktop/mobile captures with view_image against the Jobs reference. A unique disposable installation explicitly labelled all seeded metadata as QA with no provider/download proof. The web job was disabled and approval-required. The setup used only a loopback rule-validation stub, removed before serving the UI; no source account, profile or installed state was accessed.

| Point | Observed result |
| --- | --- |
| Shell and hierarchy | Existing dark rail/five-tab navigation, selected blue Inbox state, headings, dark panels and restrained borders remain consistent with the reference. |
| Truthful recovery copy | The old claim that both files still exist is replaced by journal/candidate wording. Storage label, final path, original fault and four exact candidate names appear without claiming a directory inventory. |
| Confirmation | Record review is disabled until the explicit outside-review checkbox is checked. The primary blue action records review; Go back changes no state. The dialog explains preserved files, audit history and unchanged storage availability. |
| Native narrow fit | Actual viewport and document width both measure 390px. The scroll-bounded dialog spans x=16–374, y=16–828, starts at scrollTop=0 and wraps long candidate names without horizontal overflow. The footer remains reachable by deliberate inner scrolling. |
| Keyboard correction | Initial QA exposed a pre-existing shared-dialog Tab escape. The dialog now starts focus at its top, loops Tab/Shift+Tab within enabled controls, restores focus on Go back and prevents dismissal while busy. IAB verified the loop with confirmation both disabled and enabled. |
| Real owner action | After checking all six disposable final/candidate/unknown file contents outside the UI, Record review returned success and removed the recovery row. Inbox count fell from two to one; the separately seeded interrupted-run attention remained. |
| Preservation and cleanup | All seven file names, sizes and SHA-256 hashes (marker, final, four candidates and unrelated file) matched before/after. Reload signed out, viewport override reset, tabs closed and fixture engines stopped. |

The confirmation component keeps existing removal-dialog labels and danger styling as defaults; review supplies its explicit neutral label and primary tone. Copy additions are required owner workflow guidance, not extra navigation, illustrative subscription data or download claims. The checked dialog and Inbox faithfully follow the accepted visual direction with no remaining material mismatch. UI lint/typecheck/build pass; backend owner/version/active-run/restore/audit guarantees are covered by the separately recorded Go fixtures. Seeded UI metadata is not real provider or recovery-rehearsal proof.

## Owner fetched-item history

Checked the owner web-job More menu, Fetched items page, confirmation, original-run link and resulting empty state in IAB on 2026-12-12. Latest 1280×720 and measured 390×844 screenshots were viewed at native size against the Jobs reference. Each ignored fixture created unique labelled seeded state; the job was disabled, approval-required and had no browser worker/provider access. Two metadata entries were deliberately seeded, so this establishes UI/API behavior rather than a real download history.

| Point | Observed result |
| --- | --- |
| Navigation and hierarchy | Fetched items belongs to the Jobs More menu and keeps Jobs selected in the desktop rail and compact tabs. Nested run pages retain the History group. Existing folder mark, type hierarchy, blue active state and dark surfaces remain consistent. |
| Metadata and table | Item IDs render as text, with issue period, completion time and an internal original-run link. The desktop period and Open run stay together; long item identifiers wrap. Mobile uses the existing stacked-row treatment. |
| Native narrow fit | Actual innerWidth and document scrollWidth are both 390px. The page, long identifiers, warning, checkbox and confirmation buttons fit without horizontal overflow. |
| Selection and cancellation | Forget starts disabled, one selected checkbox enables it, and the modal names only that item. Its future-download acknowledgement starts unchecked. Go back plus Refresh retains both records and resets the page selection. |
| Selected retirement | Confirming one entry removes exactly that entry and keeps the other visible. Its original-run link opens the seeded run detail; browser Back reloads the remaining entry. Select page then explicit confirmation can retire the rest. |
| Result and refresh correction | The receipt states actual forgotten/stale-preview counts and no file/download action. Empty copy says nothing is currently marked as fetched, preserving the distinction from retained audit. Idle SSE refresh now keeps the visible page instead of flashing Loading after the receipt. |
| Preservation and cleanup | All seven marker/final/candidate/unrelated file names, sizes and SHA-256 hashes stayed unchanged after the selected retirement pass. All fixture engines stopped, QA tabs closed, viewport reset and reload signed out. |

The confirmation snapshots the original record versions and stable request ID for lost-response retries; stale selections remain a backend refusal. Page size is 50, with an owner selection cap of 50 and out-of-range page recovery. The two-entry browser fixture verifies page selection, not a large-history paging stress test; Go fixtures separately cover paging/context/version boundaries and stale-selection ABA. Copy additions explain the current source/destination/filter/issue-month context and warn that enabled autonomous jobs may download forgotten items on a later run. No top-level navigation, illustrative subscriptions, profile data or fake progress was added. UI lint/typecheck/build pass. The checked states faithfully follow the accepted visual direction with no remaining material visual mismatch.
