# The stages

This is the overall plan Lineup follows, from describing the problem to handing the system over. [`SPEC.md`](SPEC.md), [`REQUIREMENTS.md`](REQUIREMENTS.md) and [`decisions/`](decisions/) are the outputs of Stages 1–4. When the work and this plan disagree, stop and decide which one changes.

## Progress

- **Stages 1–2** (current process, problem and success criteria): done; see [`SPEC.md`](SPEC.md).
- **Stage 3** (spec): done; see [`REQUIREMENTS.md`](REQUIREMENTS.md).
- **Stage 4** (options and stack): done; see [`decisions/0001-stage-4-solution-and-stack.md`](decisions/0001-stage-4-solution-and-stack.md).
- **Stage 5** (thin slice): done. One morning Sunday runs end to end with invented officers: generate, publish, email through the outbox, confirm or release by link, and an admin view (commits 4146f0d through 300b3e3).
- **Stage 6** (small steps): done. Features, in order:
  1. People and roles as data: done (commits 7421e28, dfabf44).
  2. The scheduler: done (commit 826111f and the code commit after it). Scheduled publish, reminder, freeze and deadline summary, viewer lineups, catch-up with in-app alerts, settings and the pause switch (CLI commands at first).
  3. Release and claim with standby, including its officer pages (claim, standby sign-up and withdraw, the after-deadline prompt to phone the day-of lead): done (commit c41fa27 and the code commit after it). The CRC-2 stopwatch test on three officers' phones came at the end of Stage 7.
  4. Admin screens: people and roles (officers, staff, grants, day-of lead), then base rosters and the calendar. The lineup override and settings screens are feature 8. They stay loopback-only until Stage 7. The first one sets the shared UI conventions: layout, form patterns, how HTMX is bundled, and an accessibility baseline (NFR-2).
     - People and roles: done. It added the audit log (ACC-8), deactivating an officer (OFF-3), the officer export (OFF-10) and the conventions in [`ADMIN-UI.md`](ADMIN-UI.md). Plain HTML forms for now; HTMX waits for a screen that needs it.
     - Base rosters and the calendar: done (stage6-05: the docs commit recording these decisions and the code commit after it). Team roster and RE home position screens (OFF-5), the calendar rule with Ligonier Sunday and single-date changes (CAL-1 to CAL-4, CAL-9), draft lineups generated from the calendar 14 days ahead, and moving or cancelling a published service (CAL-5).
  5. Standing unavailability (OFF-7, OFF-8, GEN-2). It comes before evening services, which skip unavailable REs (EVE-3). Done (stage6-06: the docs commit recording these decisions and the code commit after it): entered by the administrator on its own screen and the officer's page; drafts open at once, published positions are released through the deactivation path, and `unavail.Who` is ready for evening generation.
  6. Evening services, part 1: the preacher and the TEs present, the rotation order, generating and publishing (EVE-1 to EVE-6, EVE-10, EVE-11, EVE-13, GEN-5). Done (stage6-07: the docs commit recording these decisions and the code commit after it): the six evening positions, an Evening screen for the preacher and the pastors present, the rotation order and its screen, evening drafts generated 14 days ahead and picked again until publishing, the GEN-5 reminder and hold, and moving the REs who served to the back when the service starts.
  7. Evening services, part 2: changes after publishing, the evening release tier, deacon overrides and the deacon's own evening view (EVE-7 to EVE-9, EVE-12, CRC-4 evening, ACC-2). Done (stage6-08: the docs commit recording these decisions and the code commit after it): the entry can be changed until the service starts, after a confirmation page; a pastor added drops the elder picked last, who keeps his place, and a pastor removed or deactivated adds the next elder; the administrator chooses which of four pastors doesn't serve; deacons can be placed in an open position of a published evening lineup; the deacon's signed-in view is a tested rule ready for Stage 7; and the administrator is alerted when a day-of lead is unavailable.
  8. Lineup overrides, settings, the pause switch and acknowledging alerts (GEN-6, STB-7, CRC-12), with in-app alerts for failed messages (NOT-9) and alert emails. It comes after evening services, so overrides cover both formats. Done (stage6-09: the docs commit recording these decisions and the code commit after it): a page per service and per position to place, replace, remove or mark confirmed, with each position's history; moving a standby man into an open position; morning drafts and published lineups of both formats, until the service starts; the Settings screen with the pause switch; the Alerts screen; an alert for messages that fail for good; and a daily alert email to each administrator.
  9. Guides and paper: written position guides the administrator can edit (GEN-9), a printable final lineup (DAY-4) and the fallback packet (NFR-13). Decided in stage6-10: guides are a shared part plus each position's own part, plain text with steps and bullets, invented defaults in code; a print page per date and the final lineup emailed to each day-of lead at the deadline; the packet goes by email (HTML and CSV attachments) to a staff mailbox holding the `packet` role, weekly and on publish and freeze. A sanctuary floor-plan map (SVG, with position numbers and arrows) is on the backlog, beside GEN-10.

  Each feature includes the pages it needs. The day-of check-in view (DAY-2, DAY-3), the lead's standby list (STB-6, STB-7) and the officer's claim-from-the-lineup page (CRC-9) wait for sign-in in Stage 7 (decided 2026-11-29).

- **Stage 7** (hardening): done (2027-01-01). Sign-in, sessions, CSRF and the role × action test (ACC-1) wrap the admin screens built in Stage 6, then secrets, backups with a tested restore, logging and updates. It also takes the records and monitoring that depend on the real server (decided 2026-11-29): deleting lineups 30 days after the service (REC-2) and departed officers' contact details (REC-3), with backups kept 30 days or less so the deletions take effect (NFR-3); the outside heartbeat (NFR-10); and bounce reports from SES (NOT-9).
  1. Sign-in and sessions (stage7-01): done. Emailed single-use links with a confirming button, an authenticator app with printed recovery codes for administrators, sessions that expire with sign out everywhere, form tokens on every signed-in form, the signed-in person as the actor, the role × route test (ACC-1), and My page (CRC-11, ACC-10). The admin screens are no longer limited to this machine.
  2. The day-of lead's view (stage7-02): check-in marks, the standby list with tap-to-call and tap-to-text, and changes in 2 or 3 taps (DAY-2, DAY-3, DAY-5, STB-6, STB-7), from the deadline to the end of the service day, for the lead, administrators and (names only) viewers. EVE-4 now counts check-ins at the end of the service day.
  3. The lineup pages and claiming without an offer (stage7-03): signed-in pages listing every published lineup that hasn't started and showing each one, names only, for officers, pastors, viewers and administrators (a deacon sees evening services only under ACC-2); Claim beside each open morning position for an eligible officer, behind one confirming page (CRC-9); standby volunteering and withdrawing with one button; links from My page and from the assignment, standby invitation and viewers' emails. Confirming and releasing stay with the emailed links.
  4. Records and backups (stage7-04): the daily sweep deletes lineups `records_days` (default 30, at most 30) after the service (REC-2) and a deactivated person's contact details `records_days` after deactivation (REC-3); `lineup backup` makes a nightly encrypted snapshot (AES-256-GCM, key file) and `lineup restore` restores one into a new database (NFR-3); the off-site upload and its lifecycle rule wait for deployment (Stage 8).
  5. The heartbeat and logging (stage7-05): `serve` pings an outside check after each good scheduler tick (at most every 5 minutes), and `lineup backup` pings another when done or its fail address when it fails (NFR-10); the ping URLs are secrets in the environment. Logs name people only by reference, never by name, address or number, and the logger scrubs addresses, numbers and link tokens; journald keeps them 30 days or less (set in Stage 8).

  6. Bounce reports (stage7-06): SES reports bounces and complaints through SNS to a signed-only route on `serve` (signatures checked with the standard library, topic pinned in the environment), matched to the outbox by the SES message ID, and raised in the failed-message alert (NOT-9). A permanent bounce or a complaint stops email to that person until his address changes or the administrator resumes it. The SES account, SNS topic and subscription are set up in Stage 8.

  7. Secrets and updates (stage7-07): strings (SMTP credentials for SES, heartbeat URLs, the SES topic) in one root-only environment file read by systemd, and two owner-only key files: the backup key (copy in the envelope) and a new TOTP key that seals authenticator secrets in the database (not in the envelope; `lineup totp rekey` rotates it, `lineup totp reset` recovers from losing it). Lineup sends SMTP credentials only over STARTTLS. GitHub Actions run gofmt, vet, the race tests, `govulncheck` and gitleaks on every push and weekly; Dependabot proposes module and action updates (ACC-6, NFR-4, NFR-5, NFR-14).

  8. Loading the officer list (stage7-08): `lineup officers check` and `lineup officers import` load the real officers once from a CSV file with the export's columns, all or nothing, and `lineup admin` makes the first administrator (OFF-10, ACC-3). Loading the real file is part of Stage 8.

  9. The CRC-2 test (stage7-09): passed on 2027-01-01 with three volunteers, a test mailbox's web page standing in for their mail apps. All six runs took 2 taps with no help, about 12 seconds to confirm and 10 to release. The times are estimates and the men were briefed together. Print preview, the date fields by keyboard and the CI run on GitHub were checked too. Stage 8 repeats the test briefly with real messages.

- **Stage 8** (running it long term and handoff): not started. The runbook (NFR-11) is written against the real admin screens. CRC-2 is checked again with a real message sent through SES, on one iPhone and one Android phone, with a stopwatch.

## 1. Describe the current process (problem only, no solutions yet)

Map the process as it really runs today, not how it's supposed to run:

- Who does each step, and what triggers it
- What goes in, what comes out, and where the data lives
- How often it happens
- Where the exceptions and workarounds are
- What breaks or gets forgotten

This is where I interview you.

**Output:** a narrative of the current state plus a simple step-by-step map.

## 2. Define the problem and what success looks like

Write one paragraph on what's wrong. Then list 3–5 concrete signs that things are better, such as "no one re-keys data," "the deadline is never missed," or "someone can run it without me."

**Output:** a problem statement and success criteria.

## 3. Write the spec: requirements, scope, and non-goals

- Who uses it, as a short list of roles
- What it must do, written as plain "As X, I need Y so that Z" statements
- Constraints: confidentiality, who may see what, budget, and what systems it has to work with
- **Non-goals:** what you're deliberately leaving out. This is the most underrated section, because it's what keeps scope from creeping.

**Output:** a one- to three-page spec.

## 4. Weigh the options before any architecture

This is where your "blank sheet" idea really comes in. Compare two or three different kinds of solution:

- Buy or use an existing tool (something already in your ChMS, a SaaS product)
- Low-code (a structured spreadsheet, Google Forms plus Apps Script, Airtable)
- Custom software

Only after picking one do you choose a stack, and you choose it based on the constraints, not on habit.

**Output:** a short decision record of what you chose, why, and what you rejected.

## 5. Build a thin slice

Build the smallest version that works end to end for one real case, even if it's ugly. It will show you what the spec got wrong faster than more planning would.

## 6. Build in small steps

Take one feature at a time:

1. Write a short plan.
2. Build it.
3. Test it.
4. Review it yourself.
5. Commit it.

Update the spec whenever reality changes it.

## 7. Harden before real data goes in

Cover authentication and access control, secrets, backups and a tested restore, logging, and updates. These are your stated weak spots, so make this a deliberate step and not an afterthought.

## 8. Plan for running it long term and for handoff

Who runs this if you're out for a month, or leave? Write a runbook. For church software, how easily someone else can maintain it is a real requirement, not a nice-to-have.

## Working well with AI

- **Keep the spec in a file, not in chat history.** A `SPEC.md` (plus a decision log) in the project is something you can hand to any future session. Chat context fades; documents don't.
- **Separate thinking from building.** Use one conversation for discovery and design and fresh ones for build tasks, each starting from the spec.
- **Hold off on letting AI pick the stack early.** I'll default to familiar patterns unless the constraints are written down first. That's why stages 1–4 come before any code.
- **Ask for pushback.** Have AI critique the spec, point out missing edge cases, and argue for the option you didn't pick.
- **Keep tasks small and check every diff.** Review each change and run tests. Don't accept large amounts of code you haven't read, especially anything touching authentication or data.
- **Decisions belong to you, drafting to AI.** AI is good at drafting, finding gaps, and doing the routine work. You own the "why."
