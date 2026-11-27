# Lineup — Requirements

Last updated: 2026-11-27 (Stage 4 revisions). Companion to `SPEC.md` (authoritative for context and decisions) and `DECISIONS.md` (solution and stack). Stage 3 wrote these solution-neutral; Stage 4 changes are marked **[S4]**.

Priority: **M** = Must · **S** = Should · **L** = Later

## Calendar (CAL)

| ID | Requirement | Pri |
|---|---|---|
| CAL-1 | For any year, the system generates the default services: 1st Sunday morning (two services), 3rd Sunday evening, and Maundy Thursday (morning format, one service). Test: 2027 output matches a hand-built list. | M |
| CAL-2 | It works out Easter and Maundy Thursday for any year. Test: matches published dates for 2027–2036. | M |
| CAL-3 | The administrator can add, move or cancel any single service, setting its date, time, format and number of services. These changes survive regeneration. | M |
| CAL-4 | The administrator enters Ligonier Sunday each year. If it falls on a 1st Sunday, morning communion moves to the 2nd Sunday and evening stays on the 3rd. | M |
| CAL-5 | Moving or cancelling a published service notifies everyone assigned or on standby, and switches off any links already sent for that service. | M |
| CAL-6 | The deacon team for a service is the team for the month of the actual service date, including moved services. | M |
| CAL-7 | All times are Eastern time (America/New_York), and scheduled sends fire at the correct local time when daylight saving time changes. | M |
| CAL-8 | The publish, reminder and deadline timings (10, 4 and 2 days before) are settings, not fixed. | S |
| CAL-9 | The administrator has a 12-month view showing which services follow the rule and which were changed by hand. | S |

## Officers and rosters (OFF)

| ID | Requirement | Pri |
|---|---|---|
| OFF-1 | Lineup keeps its own officer list, maintained by the administrator: name, office (TE/RE/deacon), team (deacons only), active flag, email, mobile. It doesn't depend on any outside membership database. **[S4]** Text consent removed until texting is built (NOT-12). Mobile numbers are stored in one standard format (E.164) and checked on entry. | M |
| OFF-2 | Only active officers can be assigned, claim a position, or stand by. | M |
| OFF-3 | Deactivating an officer, in one action: removes him from all future services, opens his positions, alerts the administrator, and ends his access. | M |
| OFF-4 | TEs can never be placed in morning positions 1–10. | M |
| OFF-5 | Two base rosters (Team A months and Team B months), each with a 1st-service and a 2nd-service list. An RE's home position is entered once and appears in both rosters. Deacons are set per roster. No man appears twice in one service. | M |
| OFF-6 | A vacant base-roster position generates as an open position. | M |
| OFF-7 | Standing unavailability can cover a date range for 1st service, 2nd service, evening, or all three, or a single service. It applies automatically and expires on its own. | M |
| OFF-8 | Unavailability entered after a lineup is published releases the affected positions through the normal release process (CRC-3/4). | M |
| OFF-9 | Viewers can never be assigned, claim a position, or stand by. | M |
| OFF-10 | The officer list can be loaded once from a spreadsheet, and exported to one at any time. | S |
| OFF-11 | Officers can enter their own standing unavailability. | L |

## Lineup generation (GEN)

| ID | Requirement | Pri |
|---|---|---|
| GEN-1 | A morning lineup is built from the base roster for its month's deacon team, never from the previous lineup. Test: edit January's lineup; March is unaffected. | M |
| GEN-2 | Generation applies unavailability, so those positions start open. | M |
| GEN-3 | Maundy Thursday uses that month's 1st-service roster. | M |
| GEN-4 | Morning lineups publish automatically 10 days before the service, with no administrator action. | M |
| GEN-5 | If the evening preacher or the TEs present aren't entered 12 days before, the administrator is reminded. At 10 days before, the lineup is held back and the administrator is alerted. | M |
| GEN-6 | The administrator can edit any lineup, before or after publishing. The men affected are notified. | M |
| GEN-7 | Each position shows its ID, the man, his status, the trays (morning) and a link to the position guide. | M |
| GEN-8 | Tray counts are stored as data for each position number. | M |
| GEN-9 | Position guides (20 morning, 6 evening, 1 standby) are written by position number, never by name, and the administrator can edit them. | M |
| GEN-10 | A generated map showing the current names. | L |

## Confirm, release, claim (CRC)

| ID | Requirement | Pri |
|---|---|---|
| CRC-1 | Each position is in one state: Assigned (unconfirmed), Confirmed, Open or Cancelled, with a record of who changed it and when. Claiming a position counts as confirming it. | M |
| CRC-2 | Confirming or releasing takes 2 taps or fewer from a notification, with no password, in under 30 seconds. Test: stopwatch on 3 officers' own phones. | M |
| CRC-3 | **Morning release order:** first that service's standby volunteers; after 24 hours with no claim, the on-duty team's deacons; after another 24 hours, the off-duty deacons. REs aren't notified. | M |
| CRC-4 | **Evening release order:** first that service's standby volunteers; after 24 hours with no claim, every available RE not already serving. TE changes are made only by the administrator. Deacons are placed only when the administrator overrides. | M |
| CRC-5 | Standby offers go to all of a service's standby volunteers at once. | M |
| CRC-6 | Within 72 hours of the service, each 24-hour wait shortens to 4 hours. | M |
| CRC-7 | **[S4]** After the Friday deadline, a release goes straight to the administrator and the day-of lead by email. The man releasing is shown the day-of lead's name with a tap-to-call button and asked to phone him. | M |
| CRC-8 | First claim wins. If two men claim at the same moment, exactly one gets it and everyone else notified sees "filled." Test: simultaneous claims; earlier links show "filled." | M |
| CRC-9 | Any eligible RE or deacon can claim an open morning position from the lineup without having been notified. | M |
| CRC-10 | Positions already open when the lineup is published go through the same release order. | M |
| CRC-11 | An officer can see all of his upcoming assignments in one place. | M |
| CRC-12 | Every administrator override is recorded in the audit log. | M |
| CRC-13 | Two men can swap positions directly. | L |

## Standby (STB)

| ID | Requirement | Pri |
|---|---|---|
| STB-1 | Officers volunteer for standby service by service. Morning: REs and deacons. Evening: REs only. | M |
| STB-2 | A volunteer can withdraw at any time before the service. | M |
| STB-3 | Standby is capped at 3 per morning service and 2 per evening service. Once full, further volunteers are refused. | M |
| STB-4 | Standby targets are 2 per morning service and 1 per evening service. At the deadline, the administrator is alerted about any service below target. | M |
| STB-5 | Standby volunteers get first offer on releases before the deadline (CRC-3/4). | M |
| STB-6 | The day-of lead and the administrator see the standby list in sign-up order, with tap-to-call or text. **[S4]** These buttons open the phone's own call or messaging app; they are not system texting. | M |
| STB-7 | Moving a standby man into a position is a single action and notifies him. | M |

## Evening rotation (EVE)

| ID | Requirement | Pri |
|---|---|---|
| EVE-1 | For each evening service, the administrator enters the preacher and the TEs present, and can change them up to the day of the service. | M |
| EVE-2 | The TEs present, other than the preacher, fill Lakeside up to 3. The remaining Lakeside spots plus all 3 Wayside spots go to REs. Test: every case from 0 to 4 TEs present. | M |
| EVE-3 | REs are picked from a rotation order: the first available REs in the order are taken. Unavailable men are skipped and keep their place. | M |
| EVE-4 | An RE moves to the back of the order only after he actually serves, including when he claims a released spot. A man who releases keeps his place. | M |
| EVE-5 | The administrator sets the starting order once. A new RE joins at the back. A returning RE keeps his old place. | M |
| EVE-6 | Changes made on the day update the rotation order directly. Nothing records who was absent or late. | M |
| EVE-7 | If fewer RE spots are needed after publishing, the RE picked last is dropped, notified, and returned to the front of the order. | M |
| EVE-8 | If more RE spots are needed after publishing, the next RE in the order is added. | M |
| EVE-9 | If more TEs are present than there are Lakeside spots, the administrator is alerted and places the extra TE by hand. | S |
| EVE-10 | The administrator can view the order, move anyone in it, and override any pick. | M |
| EVE-11 | The deacon assistants are shown as "Arranged by the on-duty deacon team." | M |
| EVE-12 | A deacon the administrator assigns to an evening service gets that service's notice and position guide, and sees only that service. | M |
| EVE-13 | Fairness test: no available RE is picked a second time before every available RE ahead of him has been picked. Test: simulate 24 evening services with random unavailability. | M |

## Notifications (NOT)

**[S4]** Until NOT-5 is built, every message goes by email.

| ID | Requirement | Pri |
|---|---|---|
| NOT-1 | 10 days before: each assigned man receives his position, a link to his guide, and buttons to confirm or release. | M |
| NOT-2 | 4 days before: a reminder goes only to men who haven't confirmed. | M |
| NOT-3 | 2 days before: the administrator receives a summary of positions still open or unconfirmed. | M |
| NOT-4 | Release notices follow the order in CRC-3 to CRC-7. | M |
| NOT-5 | **[S4] Moved to Later.** Within 48 hours of a service, messages go by text to men who agreed to texts, otherwise by email. | L |
| NOT-6 | Every message is addressed to one person and never shows another recipient's email address or phone number. Test: inspect the sent messages. | M |
| NOT-7 | Replies go to an administrator inbox someone actually reads, never to a group. | M |
| NOT-8 | **[S4]** Deactivated officers receive nothing. (The text-consent and STOP/HELP parts moved to NOT-12.) | M |
| NOT-9 | Messages that bounce or fail are reported to the administrator. | M |
| NOT-10 | **[S4] Moved to Later with texting.** No texts between 9 pm and 7 am, except on the day of the service. | L |
| NOT-11 | Viewers receive the published lineup and the frozen lineup. | S |
| NOT-12 | **[S4] New, Later.** Agreement to receive texts is recorded, and STOP and HELP replies are honored. | L |
| NOT-13 | **[S4] New.** Notices are composed independently of the channel that delivers them, and every outgoing message passes through an outbox that records its channel, status, a unique send key and the provider's message ID. Adding a channel must not require changes to the notice logic. | M |

## Day-of (DAY)

| ID | Requirement | Pri |
|---|---|---|
| DAY-1 | Each service has a day-of lead: a default man, changeable service by service. | M |
| DAY-2 | A check-in view that works on a phone, showing every position with the man and his status, plus the standby list with tap-to-call or text (the phone's own apps). | M |
| DAY-3 | The day-of lead can reassign any position in 3 taps or fewer. | M |
| DAY-4 | A printable final lineup is available by the day before the service. | M |
| DAY-5 | Check-in marks are kept only for the day of the service and then deleted. | M |

## Roles and access (ACC)

| ID | Requirement | Pri |
|---|---|---|
| ACC-1 | Permissions match SPEC §4. Test: a table of every role against every action, each checked pass or fail. | M |
| ACC-2 | Deacons see morning services only, except as allowed by EVE-12. | M |
| ACC-3 | **[S4]** One administrator at launch. Roles are stored as data, and permission checks test the role, never a specific person, so more administrators can be added without code changes. The last administrator can't be removed. | M |
| ACC-4 | Signing in needs no password to remember. **[S4]** Sign-in is by a single-use emailed link. | M |
| ACC-5 | Each link in a message works for one officer, one assignment and one action, expires, and can't open any other data. **[S4]** Opening a link never changes anything; the change happens only on a second tap that submits a form. Releasing through a link sends the man a confirmation email. Tokens are stored only as hashes, are single-use, and are revoked when the service is moved or cancelled or the officer is deactivated. | M |
| ACC-6 | Administrator access requires a second sign-in step. **[S4]** An authenticator-app code (TOTP), with printed recovery codes. | M |
| ACC-7 | Officers and viewers see names only. Phone numbers and emails are visible only to administrators, and to the day-of lead for his own service. | M |
| ACC-8 | An audit log records who made each change, on whose behalf, when, and what changed. It's kept for 12 months (default; adjustable). | M |
| ACC-9 | Signed-in sessions expire, and officers can sign out. | M |
| ACC-10 | An officer can view his own contact details. | S |

## Records (REC)

| ID | Requirement | Pri |
|---|---|---|
| REC-1 | The lineup freezes at the Friday deadline. After that, only the administrator and the day-of lead can change it, and every change is logged. | M |
| REC-2 | The frozen lineup is deleted 30 days after the service. The only thing kept permanently is each RE's place in the rotation order. | M |
| REC-3 | When an officer leaves, his contact details are deleted within 30 days. | M |

## Non-functional (NFR)

| ID | Requirement | Pri |
|---|---|---|
| NFR-1 | Routine administrator work takes 30 minutes a month or less. Test: a time log kept for 3 months. | M |
| NFR-2 | Easy for older men to use on a phone: large tap targets, readable text, and meeting the WCAG 2.1 AA accessibility standard. | M |
| NFR-3 | Encrypted backups are made daily and stored off-site. At most one day's data can be lost, and the system can be back within 4 hours. A restore is tested every quarter. Backups are kept for 30 days or less, so the deletions in REC-2 and REC-3 actually take effect. | M |
| NFR-4 | Only the data listed in OFF-1 is collected. It's encrypted in transit and at rest. | M |
| NFR-5 | **[S4]** Every account the system depends on is owned by the church: registered to a church role address, paid with a church card, protected by two-step sign-in, with its credentials and recovery codes held in a sealed break-glass envelope by officers the Session designates. | M |
| NFR-6 | Messages come from a church email address, with the email authentication settings that stop them landing in spam. | M |
| NFR-7 | Scheduled jobs never send twice. A run missed while the system was down catches up afterward and alerts the administrator. Nothing is sent for a cancelled service. | M |
| NFR-8 | A dry run shows the generated lineup and every message without sending anything. | M |
| NFR-9 | One switch pauses all outgoing messages. | M |
| NFR-10 | The administrator is alerted when any scheduled job fails. **[S4]** An outside heartbeat check also alerts him if a scheduled job or the nightly backup doesn't run at all. | M |
| NFR-11 | **[S4]** A second person can publish a lineup, override an assignment and fill a position using only the one-page runbook. Separately, any elder can run the old email process using the fallback packet (NFR-13) and the one-page "Run Communion by email" guide, without access to Lineup. | M |
| NFR-12 | Running costs (hosting, email, subscriptions) total $25 a month or less. Build and maintenance time isn't counted. | M |
| NFR-13 | **[S4] New.** Lineup keeps a fallback packet current outside itself: the officer list with contacts, both base rosters, the next two or three lineups with fill status, and the evening rotation order, as a printable document and a spreadsheet. It is refreshed weekly and whenever a lineup is published or frozen, delivered to a restricted church mailbox, and copies older than 30 days are deleted. The administrator is alerted if a refresh fails. | M |
| NFR-14 | **[S4] New.** The source repository is public and contains no personal data or secrets: fixtures and seed data use invented names; databases, environment files, backups and exports are excluded; every commit is scanned for secrets. | M |
| NFR-15 | **[S4] New.** The source code is published under the MIT license, copyright Saint Andrew's Chapel. | M |

## Notes for Stage 5

- Texting (NOT-5, NOT-10, NOT-12) is Later. NOT-13 keeps it cheap to add: a second sender reading the same outbox, plus short text templates beside the email ones. Keep action links short enough to fit in a text.
- Build the thin slice locally first. Email can go to a local test mailbox (such as Mailpit); no cloud accounts are needed until the system goes onto a real server.
- Never use real officer names or contact details in fixtures, seeds, tests or screenshots (NFR-14).
