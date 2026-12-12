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
