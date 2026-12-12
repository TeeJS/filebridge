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
