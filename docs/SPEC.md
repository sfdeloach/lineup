# Lineup — Communion Server Coordination

## Current State, Problem Definition, and Decisions (Last updated: 2026-12-31, Stage 7)

Working name: **Lineup**. Owner: the Church Administrator, Saint Andrew's Chapel (SAC), Sanford, Florida.

Companion documents in this repository:

- [`STAGES.md`](STAGES.md) — the overall project plan (8 stages) and progress.
- [`REQUIREMENTS.md`](REQUIREMENTS.md) — numbered, testable requirements.
- [`decisions/0001-stage-4-solution-and-stack.md`](decisions/0001-stage-4-solution-and-stack.md) — Stage 4 decision record: solution choice and stack.

> **Public document.** This version refers to people by role only. Personal names, contact details, account details and continuity arrangements are kept privately by the church and must never be committed to this repository.

---

## 1. Current state

### 1.1 Calendar

- Default pattern:
  - 1st Sunday: morning communion at both services.
  - 3rd Sunday: evening communion.
  - Maundy Thursday (Thursday of Holy Week): evening service, run in the **morning format**.
- Known exceptions:
  - Christmas can move the evening communion.
  - Easter can move the morning communion.
  - If Ligonier Sunday falls on the 1st Sunday, morning communion moves to the 2nd Sunday; evening typically stays on the 3rd Sunday.
- Requirement: default rule plus manual override for any single date (add, move, cancel).
- **How it works** (Stage 6): the rule is worked out for any year, with Easter (and so Maundy Thursday) computed. The administrator enters each year's Ligonier Sunday and any single-date change; a change belongs to the rule date it replaces, so it survives the rule being worked out again. Each morning-format service's lineup is generated from the base roster 14 days before the service (a setting); each evening one at the same time, from the preacher and TEs entered and the rotation order (§5). Moving or cancelling a published service cancels its lineup and tells everyone serving or on standby; a moved service's lineup is drawn up afresh for its new date.

### 1.2 Officers

- About 45 active officers: 4 teaching elders (TE, also referred to as pastors), 13 ruling elders (RE), about 28 deacons.
- Only active officers may serve. No retired officers or other men.
- Deacons are split into **Team A** (always odd months) and **Team B** (always even months), each with a team leader. The deacons run their own duty system.
- On-duty deacons are preferred for morning communion; an off-duty deacon may fill in.

### 1.3 Morning format (1st Sunday, both services; Maundy Thursday)

- 20 positions: numbers 1–10, each on Lakeside (L) and Wayside (W). "Lakeside" and "Wayside" are preferred over "left" and "right", which are relative to the direction you're facing.
- Tray counts are fixed by position number and are the same on both sides:

  | Position | Bread / Wine |
  | -------- | ------------ |
  | 1–2      | 1B / 2W      |
  | 3–5      | 1B / 1W      |
  | 6–9      | 2B / 2W      |
  | 10       | 1B / 1W      |

- **Serving sequence, positions 1–9 (a "stack" of 18 men):**
  1. 18 men line up at the back of the sanctuary.
  2. **Bread:** process forward and receive bread trays from the TEs (including the preacher, who comes down from the pulpit). Serve assigned sections. Return to the back and stack empty trays on the rear tables.
  3. Form up without trays, process forward, and sit in the reserved front rows. The congregation partakes of the bread together; the TEs serve the bread to the servers.
  4. **Wine:** stand and receive wine trays from the TEs. Serve assigned sections. Return to the back and stack empty trays.
  5. Form up without trays, process forward, and sit in the reserved front rows. The TEs serve the wine to the servers.
  6. Remain seated at the front until the end of the service.
- **Position 10 (the cry room position, Lakeside and Wayside):**
  - Does **not** process with the stack; stationed at the rear corners near the tray tables.
  - Serves the cry rooms (two total, one each side), the audio and sound booths (Lakeside only), and the seating along the wall aisle (one each side).
  - Keeps backup trays in case positions 1–9 need them (a dropped tray, or running out in a high-attendance service).
  - Helps the 18 stack their trays after the bread and again after the wine.
- **Who serves:** any active RE or deacon, in any mix. Pastors (TEs) hand out trays and serve the servers, but do not serve the congregation (this differs from the evening format).
- **Base rosters:** there are **two base rosters**, one for Team A months and one for Team B months, each with a 1st-service and a 2nd-service list. Every RE is expected to serve both morning services and has **one permanent home position**, which appears in both base rosters. Sunday School conflicts are handled as standing unavailability, not as roster differences. Deacons' positions are set per roster.
- **Existing instructions:** the map currently in use refers to specific men by name; the instructions must be rewritten by position number.
- **Position guides** (Stage 6): each guide is a shared part (the sequence for positions 1–9, position 10, the evening format, or standby) followed by the position's own part (sections served, extra duties such as the transepts'), shown with its trays. The administrator edits each part as plain text: blank lines between paragraphs, lines starting `1.` for steps and `- ` for bullets. Lineup ships invented placeholder text written by position; an edited part can be reset to it. Edits are in the audit log without the text. Anyone with a guide's link can read it, so it never names anyone.

### 1.4 Evening format (3rd Sunday)

- 6 serving positions, unnumbered: **transept, side, center** on each side (Lakeside and Wayside). There is no existing map.
- Transept duties:
  - Wayside transept also serves the organist.
  - Lakeside transept also serves the pastor in the pulpit.
- **Lakeside:** TEs who are present, except the preacher, who stays in the pulpit (unlike the morning format, where the preaching pastor assists); REs fill any remaining spots. Usually at least 1 RE; more if a pastor is absent.
- **Wayside:** REs.
- When a guest preaches, the senior pastor does not participate in the liturgy, so normally no more than three TEs are available. If more TEs are present than Lakeside spots, the administrator decides by hand.
- Deacons serve only as a last resort (not enough REs attend to fill the positions).
- **The preaching schedule is unpredictable** and sometimes changes the week of the service; it must be entered by hand.
- **2 deacon assistants** (one per side), chosen by the on-duty evening deacons among themselves (typically four deacons are on duty per evening service).

### 1.5 How it's done today

A ruling elder coordinates serving:

1. One to two weeks before a service, he emails about 40 officers, typing the recipient list by hand.
2. He attaches a Word document: the "Primary" base roster, a list of replacements, and the full roster for each service, with open positions marked "??????". Revisions go out as "2nd Pass," "4th Pass," and so on.
3. He also attaches a PDF map with names printed on the positions.
4. Everyone is assumed to be serving and must reply if he can't.
5. A reply-all thread follows. He fills openings and re-sends, sometimes up to the night before.
6. On Sunday, he is the point person and checks men in.

The pastoral assistants are copied to keep the pastors informed. They are not officers and may not serve Communion.

Communication today is almost entirely email, with an occasional phone call.

### 1.6 Pain points

- **Single point of failure:** one man, his inbox, and his files.
- **Reply-all chaos** across about 40 recipients.
- **Version confusion:** file names and dates don't match the contents.
- **Instructions and the map are tied to names:** they break on every substitution and still show resigned officers.
- **Fill-ins arrive unprepared:** they don't know their trays, sections, or sequence.
- **No confirmation:** dropouts surface minutes before the service, and deacons are recruited during the sermon.
- **Contact data is scattered** across several systems and personal lists.
- **The evening rotation is unbalanced:** fixed two-month blocks repeat the same months every year.

---

## 2. Problem statement

> Communion serving at SAC depends on one elder coordinating about 45 officers through reply-all email and hand-edited documents. Positions get filled late or not at all, substitutes arrive unsure of their duties, and the whole process is at risk of breaking down when the coordinator steps away. SAC needs one dependable way to publish each service's lineup, let officers confirm, release, or claim positions themselves, give every server clear instructions for his position, and keep the evening rotation fair. All of this should be maintainable by the Church Administrator with minimal effort each month.

## 3. Success criteria

1. **Coverage:** all positions confirmed by the deadline for at least 90% of services. No recruiting during the sermon.
2. **No reply-all:** officers release and claim positions themselves; the administrator handles exceptions only.
3. **One source of truth:** everyone authorized sees the same current lineup.
4. **Prepared servers:** every server can see his position, trays, sections, and steps, written by position rather than by name.
5. **Light admin load:** under 30 minutes a month of routine work.
6. **Fair evening rotation:** REs serve in rotation; no available RE serves twice before every other available RE has served once.
7. **Low friction:** confirming or releasing takes under 30 seconds on a phone, with no password to remember.
8. **Continuity:** someone else can run it from a one-page runbook, and if Lineup cannot be maintained, any elder can revert to the email process using the fallback packet.

## 4. Roles

- **Administrator** (the Church Administrator):
  - Maintains officers, base rosters, calendar and overrides, position guides, evening preacher and pastor availability, and the evening rotation order.
  - Can act on behalf of anyone and override anything.
  - **One administrator at launch.** More can be added later without code changes: roles are data, and the last administrator can't be removed.
  - The administrator may be an officer or a staff member (see below).
- **Officer:**
  - Confirms, releases, and claims positions; volunteers for standby; sees his position guide and the full lineup with fill status.
  - Deacons see, confirm, release, claim, and volunteer for morning services only. They do not use the application for evening services, except a deacon the administrator assigns to an evening position, who sees that service only.
- **Pastor (TE):** sees the lineup; the administrator enters his evening availability.
- **Viewer** (pastoral assistants): read-only lineup; receives the published and frozen lineup.
- **The lineup pages** (Stage 7): signed in, officers, pastors, viewers and administrators see every published lineup that hasn't started, a page per service, names only: each position with the man and his status (with the trays and a link to the guide), the standby names, and for an evening service the deacon assistants line. Drafts are never shown. A deacon sees an evening service only as above. An eligible officer claims an open morning position, and volunteers for or withdraws from standby, from these pages; pastors, viewers and staff only look. A man confirms or releases his own position from the emailed links, not from these pages. My page links to them, and so do the assignment email, the standby invitation and the viewers' published and frozen emails.
- **Day-of lead:** a default man, changeable for any service. Has a check-in view and the standby list. He is an active officer. **Day-of view** (Stage 7): a signed-in page per service, open from the deadline until midnight at the end of the service day. The lead of that service and the administrators see it with phone numbers and act on it; viewers see it read-only, names only; other officers can't open it. Leading a service lets a deacon see that one service, even an evening one. He finds it on My page, in his deadline email and from the administrator's service page.
- **Staff** (Stage 6): people who use Lineup but aren't officers, such as the pastoral assistants and the Church Administrator. Lineup keeps only their name, email and an active flag. Staff can never serve, stand by or claim a position.
- **Fallback mailbox** (Stage 6): the restricted church mailbox that receives the fallback packet is kept as a staff record holding the `packet` role, granted to staff only. Its address is kept in Lineup, never in this repository.
- **How roles are stored** (Stage 6): administrator and viewer are role grants held as data. Administrator can be granted to an officer or a staff member; viewer to staff only. Officer, pastor and office (TE, RE, deacon) come from the officer record. The day-of lead is set per service. Permission checks test the role, never a person.

## 5. Decisions

- **Officer record:** office (TE, RE, or deacon); team (A or B) for deacons only. **Lineup keeps its own officer list, maintained by the administrator, with no dependency on any outside member database.**
  - **Editing and deactivating** (Stage 6): office and team can't change while the man is on a base roster or holds an upcoming position. Deactivating releases his upcoming positions through the normal process, takes him off standby, revokes his links and clears him as day-of lead, in one confirmed action; his base-roster places stay and are skipped. The officer list exports to a spreadsheet (CSV).
  - **Loading the list** (Stage 7): the real officers go in once, from a CSV file with the export's columns, by a command on the server. A check command first lists every problem by line and column, without repeating what a cell holds, and changes nothing; the load then takes every row or none, and is refused once any officer exists. It loads officers only: staff, roles, base rosters, home positions and the rotation order (which starts in the file's order) are entered on the admin screens. Messages are paused until the rosters are in. The file never enters the repository and is deleted from the server afterwards.
- **Morning lineups** are generated from the base roster for the deacon team on duty that month (odd months → A, even months → B), never from the previous month's lineup.
  - The deacon team is always the team for the month of the **actual service date**, including services moved for Christmas, Easter, or Ligonier Sunday.
  - Maundy Thursday uses the deacon team for its month and that month's **1st-service** roster.
- **Standing unavailability:** date-ranged ("unavailable for 1st service, Nov 1 – Jan 31") or for a single service. Applies automatically and expires on its own.
  - **How it works** (Stage 6): the administrator enters it for an active RE or deacon (officers entering their own is for later). Each entry is a date range, inclusive, and any of 1st service, 2nd service and evening; a single service is a one-day range. Maundy Thursday counts as evening. No reason is kept. An entry is removed and entered again rather than edited, and is deleted the day after it ends; the audit log records each one added or removed.
  - A man's positions in services it covers are generated open, with the base roster unchanged; drafts already generated open at once, and removing the entry puts him back in drafts where his place is still open. A published position is released through the normal process, as when an officer is deactivated, after the administrator has seen what will happen and confirmed. He leaves those services' standby lists, his links for them stop working, and he gets one email saying what was released. While it applies he is not offered positions, invited to stand by, or able to claim or stand by in those services.
- **Default is "serving unless released,"** plus an explicit confirmation. An unconfirmed man remains assigned and is flagged to the administrator at the deadline.
- **Release and claim:** a man releases his position; eligible men are notified in tiers; the first to claim it gets it. No approval needed. The administrator can override.
  - **Morning:** (1) that service's standby volunteers, all at once; (2) after 24 hours unclaimed, the on-duty team's deacons; (3) after another 24 hours, the off-duty deacons. REs are not notified, but any eligible RE or deacon may claim an open morning position from the lineup.
  - **Evening:** (1) that service's standby volunteers, all at once; (2) after 24 hours unclaimed, all available REs not already serving. TE changes are made by the administrator; deacons only by administrator override.
  - Within 72 hours of the service, each 24-hour wait shortens to 4 hours.
  - **After the deadline**, a release goes directly to the administrator and the day-of lead by email, and the man releasing is shown the day-of lead's name with a tap-to-call button and asked to phone him. This is the one place an officer sees another man's phone number (a deliberate exception to ACC-7, Stage 6): only the day-of lead's mobile, only on that release page, only to the man releasing a position in that service, and only until the service ends.
  - **How tiers run** (Stage 6): each open position has its own clock. Standby offers go out at once when a position is released. The next tier is due 24 hours after the current one began, or 4 hours into the last 72 hours before the service, whichever comes first. For example, a release 80 hours out moves on at 68 hours, not 56. A tier with nobody in it moves on at once. The exception is a position already open at publishing: its standby tier waits the full time, so men answering the standby invitation get the first offer. Nobody is offered the same position twice, and no man is offered a position in a service he already serves. Offers stop at the deadline.
  - **Claiming** (Stage 6): each man offered gets his own claim link for that position. The first to claim it gets it, and claiming counts as confirming. He leaves that service's standby list and is emailed his guide with a release link. A later claimer sees "filled" without a name. If the service still has standby room and he can stand by, he is offered a button to volunteer instead. An eligible officer may claim without having been offered (CRC-9). **From the lineup page** (Stage 7): a Claim button beside each open morning position, for an eligible RE or deacon, until the deadline; it opens a page saying what he is taking, and its button claims it, so a claim is 2 taps from the lineup. It counts as confirming, as by link, and he is emailed his guide with a release link. If someone claimed it first he sees "filled" without a name, with the standby button if there's room. Open evening positions are claimed only from an offer (tiers first, CRC-4).
  - **Freezing** (Stage 6): at the deadline, claims, offers and tiers stop. A man can still confirm his own position, and a release follows the after-deadline rule above. Both are recorded with the lineup.
  - **Overrides** (Stage 6): the administrator changes a lineup by hand, one position at a time:
    - He can place a man in an open position, replace a man, remove a man (his position opens), or mark a man confirmed on his behalf.
    - He can do this on morning drafts and on any published lineup until the service starts, including after the deadline.
    - Evening drafts are picked again on every change, so they change only through the Evening entry and the rotation order. A pastor's spot changes only through the Evening entry.
    - There are no swaps (CRC-13).
    - A man placed must be an active RE or deacon, available for the service, and not already serving in it.
    - Nobody is told of a change to a draft. In a published lineup:
      - The man placed is emailed his position with confirm and release links.
      - The man removed gets one email with no links, and his links for that position stop working.
      - A replacement fills the spot without offers.
      - A position opened by a removal is offered in tiers before the deadline, never to the man removed. After the deadline it isn't offered, and the day-of lead gets one email listing the change.
    - Removing or replacing in a published lineup first shows what will happen and who will be told.
    - Every change is kept in the lineup's history, shown per position, and deleted with the lineup.
    - A man who released or was removed from a position is never offered it again, though the administrator may place him.
- **Day-of changes** (Stage 7): from the deadline until the end of the service day, the day-of lead (or an administrator) puts a standby man or any eligible officer into a position, open or replacing its holder, or leaves a position empty. No swaps. Before the service day the men affected are emailed as for an administrator's override, after a confirmation page for a removal or replacement, and the lead isn't emailed his own change. On the service day nobody is emailed (he tells them in person), changes are allowed after the service starts, and a man moved in is placed confirmed and checked in. Each change is in the position's history with who made it.
- **Standby list:** men volunteer directly for each service (morning: REs and deacons; evening: REs only); the administrator can override.
  - Cap per service: 3 morning, 2 evening.
  - Target per service: 2 morning, 1 evening; the administrator is alerted at the deadline if below target.
  - Standby volunteers get first offer on releases before the deadline. A man who volunteers while a position in that service is already being offered gets that offer too (Stage 6).
  - **Invitation** (Stage 6): when a date's lineups publish, each officer who may stand by receives one email for that date. It has a sign-up link for each service he isn't serving in. His sign-up confirmation carries a link to withdraw.
  - **From the lineup page** (Stage 7): a signed-in officer who may stand by volunteers with one button, and withdraws with another, until the service starts. Volunteering there sends the same confirmation with a withdraw link, and he is offered any position in the service being offered then.
  - **The lead's standby list** (Stage 7): on the day-of view, in sign-up order, each man with tap-to-call, tap-to-text and "Put in a position". The administrator sees the same page.
  - **Moving a standby man into a position** (Stage 6) is one action on the lineup's page: the administrator chooses an open position beside his name. He is placed unconfirmed and emailed his position with confirm and release links. He leaves the standby list, and the position's offers stop. To put him in a filled position, the administrator replaces its holder.
- **Evening:**
  - Elders only in the system. Deacon assistants are shown as "Arranged by the on-duty deacon team."
  - The administrator enters the preacher and available TEs; the system works out how many RE spots there are.
  - REs are selected **service by service from a rotation order** ("who is next"), not from counts or history.
    - An RE moves to the back only after he actually serves (including claiming a released spot). A man who releases or is unavailable keeps his place.
    - The administrator sets the starting order; new REs join at the back; returning REs keep their place.
    - If fewer RE spots are needed after publishing, the RE picked last is dropped and returns to the front. If more are needed, the next in rotation is added.
  - If no RE is available, the administrator may assign a deacon to an evening position as a manual override.
  - **How it works** (Stage 6):
    - **Entering:** the administrator enters each evening service's preacher and the TEs present on the Evening screen. The entry belongs to the calendar occasion, so it survives a move. The preacher is an active TE or "a guest preacher"; no guest name is kept. A TE who preaches is left out of Lakeside. Saving the form once counts as entered, even with no TEs present.
    - **Positions:** the six evening positions are Lakeside and Wayside transept, side and center. TEs present fill Lakeside transept, then side, then center, and are placed as confirmed, with no email or links. REs fill Wayside transept, side and center, then the Lakeside spots left over, from center inward, so the RE picked last always holds the spot the next TE would take. If more than three TEs are present, the first three by name are placed and the administrator is alerted.
    - **Generating and publishing:** an evening lineup is generated `generate_days` before the service, like a morning one. Its RE picks are worked out again whenever the entry, the rotation order or anyone's unavailability changes, and once more just before publishing. If nothing is entered two days before publishing (12 days before the service by default), each administrator is emailed and alerted. At publishing it is held back and alerted. Saving the entry later publishes it at once (and freezes it, if the deadline has passed).
    - **Changing a published lineup:** the entry can be changed until the service starts. Saving it first shows the administrator each position that changes and who will be told, and changes nothing until he confirms. TEs are laid out again, transept first and by name, and a TE who only moves between Lakeside spots isn't told.
      - Fewer RE spots: the man holding each spot a TE now takes is dropped. That is the RE picked last, unless releases or claims changed who holds it. He gets one email (no links), his links for that position stop working, and he keeps his place in the order. Nothing moves until the service starts, so he is still ahead of everyone who hasn't served since he was picked, apart from men skipped as unavailable; this is how he "returns to the front". If that spot is open, the TE takes it, its offers stop, and nobody is dropped.
      - More RE spots: each spot a TE leaves goes to the next RE in the order who can be picked, as at generation. He is emailed his position with confirm and release links. If nobody can be picked, the spot opens and is offered in tiers.
      - After the deadline the same changes are made, the men affected are still emailed, and the day-of lead gets one email listing the changes. A spot left open isn't offered.
      - A TE deactivated after publishing leaves the entry, so his spot goes to the next RE in the same way.
    - **More than three TEs:** this happens only when a guest preaches, and then every Lakeside spot is a TE's. The administrator chooses on the Evening screen which pastor doesn't serve; until he does, it is the last by name and he is alerted. No RE is dropped for an extra TE.
    - **Deacons:** the administrator may place an active deacon, available that evening and not already serving, in an open position of a published evening lineup. He is emailed his position, guide, and confirm and release links, and its offers stop. If he releases it, it is offered in tiers like any other. Deacons are never in the rotation, invited to stand by, or offered evening positions. Until sign-in (Stage 7), his emails and link pages are his view of that service; once signed in, a deacon sees an evening service only while he holds a position in it.
    - **Day-of lead:** when a lineup publishes, the administrator is alerted if that service's day-of lead is unavailable for it, and the deadline summary says so too. The lead isn't changed automatically.
    - **The rotation order** is kept permanently, one place per RE. A man who is deactivated, or whose office changes, keeps his row, so a returning RE keeps his place. A new RE joins at the back. The administrator sets the order, or moves anyone, by entering places; his changes are in the audit log. Moving the order picks the draft lineups again. Once a lineup is published, the administrator overrides one pick by replacing or placing an RE by hand. This changes that service only: the order is unchanged, the man placed moves to the back only if he serves, and an RE he replaces keeps his place. A later change to the entry still drops whoever holds the spot a pastor takes.
    - **Moving to the back:** when an evening service starts, every RE then holding a position in it moves to the back, keeping their order among themselves. This happens at the end of the service day (Stage 7): an RE then holding a position moves if he was checked in; if nobody in that service was checked in, holding the position counts as serving. A man who released keeps his place; a cancelled service moves nobody. An RE picked for an earlier evening service that hasn't moved yet is skipped for a later one.
- **Schedule for a Sunday service:**

  | When                               | What happens                                                                        |
  | ---------------------------------- | ----------------------------------------------------------------------------------- |
  | 10 days before, 9:00 am            | Lineup published                                                                    |
  | 4 days before (Wednesday), 9:00 am | Reminder to anyone unconfirmed                                                      |
  | 2 days before (Friday), 5:00 pm    | Confirmation deadline; lineup frozen; anything unresolved goes to the administrator |
  | Day of                             | Day-of lead uses the check-in view and the standby list                             |
  - Times are Eastern. The offsets and times of day are settings; these are the defaults (Stage 6). Settings are kept in Lineup and change without a restart. The administrator changes them on the Settings screen, where they are saved together and checked as a whole, or from the command line. Services already generated keep their start times when a default time changes; one is moved on the Calendar.
  - **Catch-up after downtime** (Stage 6): a missed job runs once Lineup is back, if it is still useful, and the administrator is alerted. Publish and the deadline (freeze and summary) run late any time before the service starts; the reminder runs only before the deadline. A job too late to be useful is skipped, with an alert. A job more than 10 minutes late also alerts. Nothing runs for a cancelled service.
  - **Alerts** (Stage 6): the administrator sees open alerts on the Alerts screen and marks them seen, one at a time or all of one kind. A message that fails for good raises an alert that names the recipient and the kind of message, never an address. Each administrator gets one email a day (at a set time, 7:00 am by default) listing new alerts still open. **Bounce reports** (Stage 7): SES's bounce and complaint reports arrive through SNS at a signed-only route on Lineup and raise the same alert, saying whether the message bounced, wasn't delivered or was marked as spam. A permanent bounce or a complaint stops email to that person until his address is changed or email is resumed on his page; messages meanwhile fail and are alerted. **The outside heartbeat** (Stage 7): `serve` pings an outside check after each good scheduler tick, at most every 5 minutes, and the nightly backup pings another when done (or its fail address when it fails). If the pings stop, the service emails the administrator. The in-app alerts say what ran badly; the heartbeat says that nothing ran.
  - **Pause** (Stage 6): one switch, on the Settings screen or the command line, holds every outgoing message in the outbox. Scheduled jobs still run, so the lineup still publishes and freezes on time. When the switch is turned off, held messages are sent, except any that no longer apply (the service has started, the man has released or confirmed, or a reminder is past the deadline).
  - **Deadline summary** (Stage 6): each administrator gets one message for the day, listing for each service the open positions, the men still unconfirmed, and a missing day-of lead. Names only. Standby below target is added when standby is built.
  - **Viewers** (Stage 6) get one message for the day when the lineup is published and another when it freezes, names only.
  - The same offsets apply to services on other days, such as Maundy Thursday: they count calendar days back from the service date. "The deadline" means 2 days before; for a Sunday service that is the Friday.
  - **Link lifetimes** (Stage 6): confirm and release links expire when the service starts. Claim links stop working once the position is filled, and at the deadline, when the lineup freezes. Standby sign-up and withdraw links expire when the service starts.

- **Records:** (deletion is built in Stage 7, with the backups) the lineup freezes at the deadline (changes after that by the administrator or day-of lead only, logged). The frozen lineup is deleted 30 days after the service, together with its history of changes, including administrator overrides. The 12-month audit log covers changes to people, roles, rosters, the calendar and settings; it records who and what by ID and name, never contact details (Stage 6). Email and mobile changes are logged as changed, without the values; settings changed from the command line are logged too; the 12 months is a setting. Check-in marks are deleted after the day of the service (Stage 7: one mark, "here", per man per service, set and cleared on the service day by the lead or an administrator, not kept in the history; deleted by the daily sweep after the day, an evening service's once it has moved the rotation). **Printable lineup** (Stage 6): the administrator prints a date's final lineup from a print-styled page, one sheet per service, names only; each day-of lead is emailed the final lineup of his services at the deadline, names only. Only the evening rotation order is kept permanently. No attendance, lateness, or no-show records. Fallback-packet copies older than 30 days are deleted. **How it works** (Stage 7): the daily sweep deletes services more than `records_days` (default 30, at most 30) days past, with their history, and a deactivated person's email and mobile `records_days` after deactivation, keeping his name and rotation place. Nightly encrypted backups are kept 30 days or less, so a deletion is gone from them within the following 30 days. **Logs** (Stage 7) are for running the system: they name people only by reference (such as `officer:3`), never by name, email or number, hold no tokens, keys or IP addresses, and are kept 30 days or less (journald, set by the runbook). The logger replaces anything that looks like an email address, a phone number or a link token.
- **Communication:** **email only**, every message individually addressed, from a church role address. Text messaging is deferred; the design keeps it easy to add (see the [Stage 4 decision record](decisions/0001-stage-4-solution-and-stack.md)). Tap-to-call and tap-to-text buttons open the user's own phone apps; they are not system texting.
- **Continuity:** if Lineup cannot be maintained, SAC reverts to the email process in §1.5. Lineup keeps a **fallback packet** current outside itself (officers with contacts, both base rosters, upcoming lineups, the rotation order), delivered to a restricted church mailbox, with copies older than 30 days deleted.
  - **How it works** (Stage 6): one email to the mailbox holding the `packet` role, with a print-styled HTML document and four CSV files (officers with contacts, both base rosters, the next three lineups with fill status, the rotation order). It is built when it is sent; Lineup keeps no copy. It goes out weekly and whenever a date's lineups publish or freeze. A send that fails for good raises the failed-message alert, and having no mailbox raises its own alert. The mailbox deletes copies older than 30 days by a retention rule, which the runbook sets up. The church keeps its account and break-glass arrangements privately.
- **Signing in** (Stage 7): no passwords. A person asks for a sign-in link on the sign-in page and is emailed one that works once, for 15 minutes; opening it shows a button, and the button signs in. The page never says whether an address is known. Officers, viewers and administrators can sign in; the fallback packet's mailbox and anyone inactive can't. Administrators also type a code from an authenticator app on their phone, set up at their first sign-in, with printed recovery codes for a lost phone; another administrator, or for the last one a command on the server, resets a lost app. The first administrator is made by a command on the server. Sessions last 30 days without use (90 at most), or 2 hours (12 at most) once past the app step, and anyone can sign out on every device. Each officer has a page of his upcoming positions and his own contact details. **Secrets on the server** (Stage 7): authenticator-app secrets are sealed in the database with their own key file, kept apart from the backup key and not in the envelope (a lost key means each administrator sets up his app again); SMTP credentials for SES, the heartbeat URLs and the SES topic come from one root-only environment file, and Lineup sends credentials only over STARTTLS.
- **Budget:** running costs of **$25 per month or less**; projected about $7–8.
- **Solution and stack:** build our own. Go, SQLite, Caddy and systemd on AWS Lightsail; email through Amazon SES. See the [Stage 4 decision record](decisions/0001-stage-4-solution-and-stack.md).
- **Code:** this public repository, MIT license, copyright Saint Andrew's Chapel. No personal data or secrets in the repository (NFR-14).

## 6. Out of scope (for now)

- Preparing the elements and the deacons' other duties.
- Evening deacon assistant selection.
- Attendance and no-show tracking.

## 7. Ideas for later

- Text messaging for time-sensitive messages within 48 hours of a service (NOT-5, NOT-10, NOT-12).
- A second administrator.
- Expanded position guides and training material (including a generated map with the current names).
- Integration with the deacons' preparation work.
- Officers entering their own standing unavailability.
- Direct swaps between two men.
- Passkeys for sign-in.
