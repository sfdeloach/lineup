# Lineup

Lineup coordinates the elders and deacons who serve Communion at
[Saint Andrew's Chapel](https://www.sachapel.com) in Sanford, Florida.
It replaces a reply-all email thread and hand-edited Word documents
with one place to publish each service's lineup, confirm or release
positions, and fill openings.

> **Status:** in development. Not yet in use.

## What it does

- Generates the year's Communion services from the church's calendar
  rules, with manual changes for exceptions.
- Builds each morning lineup from base rosters and each evening lineup
  from a fair rotation of ruling elders.
- Emails each man his position, trays and serving instructions, with
  links to confirm or release. No password needed.
- Offers released positions to standby volunteers first, then to
  others in timed tiers. The first to claim it gets it.
- Gives the day-of lead a phone-friendly check-in view and standby list.
- Keeps only what it needs. Lineups are deleted 30 days after the
  service, and no attendance records are kept.

## Documentation

- [Stages](docs/STAGES.md): the overall project plan and progress
- [Specification](docs/SPEC.md): context, roles, decisions
- [Requirements](docs/REQUIREMENTS.md): numbered, testable requirements
- [Decision records](docs/decisions/): solution and stack choices
- [Admin screen conventions](docs/ADMIN-UI.md): layout, forms, HTMX and accessibility

## Stack

Go (standard library, `html/template`), plain HTML forms, SQLite, Caddy and systemd,
hosted on AWS Lightsail, with email through Amazon SES. See
[the Stage 4 decision record](docs/decisions/0001-stage-4-solution-and-stack.md)
for the reasons behind each choice.

## Development

Requires Go (see `go.mod`) and, for email, Docker to run
[Mailpit](https://mailpit.axllent.org), a local test mailbox.

### Run it locally

This runs one communion Sunday end to end with invented officers. Email
goes to Mailpit; nothing leaves your machine.

```sh
docker run -d --rm --name lineup-mailpit \
  -p 127.0.0.1:1025:1025 -p 127.0.0.1:8025:8025 axllent/mailpit

go run ./cmd/lineup seed                 # invented people from testdata/seed.json
go run ./cmd/lineup calendar 2027        # the year's Communion dates (nothing changes)
go run ./cmd/lineup generate 2027-01-03  # both morning services now, Team A roster
go run ./cmd/lineup publish 2027-01-03   # queue one email per assigned man
go run ./cmd/lineup totp keygen -totp-key totp.local.key  # once: the key sealing authenticator secrets
LINEUP_TOTP_KEY_FILE=totp.local.key go run ./cmd/lineup serve  # web pages + email delivery
```

`serve` won't start without the TOTP key (see Secrets on the server
below). `*.local.*` files are git-ignored.

You don't need `generate` in normal use. `serve` generates each
service's draft lineup from the calendar on its own, 14 days before the
service (`generate_days`): a morning-format one from the base roster as
it is then, an evening one from the preacher and pastors entered and the
rotation order (see Evening below). The calendar is the rule (the 1st
Sunday morning at 9:30 and 11:00, the 3rd Sunday evening, and Maundy
Thursday in the morning format) plus each year's Ligonier Sunday and
any single-date changes. The default times are settings
(`morning_times`, `evening_at`, `maundy_at`).

The seed holds invented officers and base rosters, plus staff (people who
aren't officers): one administrator, two viewers and the fallback
packet's mailbox, held as role grants, and a default day-of lead. The
administrator gets the deadline summary, viewers get the published and
final lineups, and the day-of lead gets the final lineup of the services
he leads.

Each position email links to the position's guide (`/guide/L3`; the
standby emails link to `/guide/standby`): its trays, the steps it shares
with similar positions, and its own sections and duties. The text
shipped is an invented placeholder written by position; the
administrator replaces it on the Guides screen.

The **fallback packet** goes to the mailbox holding the packet role
whenever a date's lineups publish or freeze, and at least once a week:
a printable `packet.html` (officers with contact details, both base
rosters, the next three lineups and the rotation order) and the same
lists as four CSV files. Lineup keeps no copy. Set the mailbox itself to
delete messages older than 30 days.

`serve` also runs the scheduler. Every minute it publishes lineups 10
days before at 9:00 am, reminds unconfirmed men 4 days before at 9:00 am,
and at 5:00 pm 2 days before freezes the lineup and sends the summary
(Eastern time). To see it without waiting, move a job's time with a
setting:

```sh
go run ./cmd/lineup jobs                         # what runs when (nothing is sent)
go run ./cmd/lineup settings set publish_days 40 # publish now due; serve runs it within a minute
go run ./cmd/lineup settings                     # every setting, and which are defaults
go run ./cmd/lineup pause                        # hold all outgoing email; jobs still run
go run ./cmd/lineup resume
go run ./cmd/lineup alerts                       # missed or late runs, failed jobs and sends
go run ./cmd/lineup alerts ack 1
```

The settings, pause switch and alerts are on the admin screens too.

- Mailpit: <http://localhost:8025>. Open an email and follow its confirm
  or release link.
- Sign in: <http://localhost:8080/signin>. Enter an address from the
  seed (`admin.avery@example.org` is the administrator) and open the
  emailed link in Mailpit. There's no password. Use the same address as
  the links in the emails (`LINEUP_BASE_URL`): the sign-in belongs to
  that name, so `127.0.0.1` is a different site to the browser.
  - The link works once, for 15 minutes. Opening it only shows a **Sign
    in** button: the button signs you in, so an email scanner that opens
    links can't.
  - The request page says the same thing whether or not an address is
    known. Only active officers, viewers and administrators are sent a
    link, never the fallback packet's mailbox. One address gets at most
    3 links in 15 minutes, and one connection may ask 10 times.
  - Sign-in emails go out even while messages are paused.
  - **Administrators** also need a code from an authenticator app. At
    the first sign-in Lineup shows a setup key (and a link that adds it
    to the app on a phone), asks for a code to check it, then shows 10
    one-use recovery codes to print. Five wrong codes sign you out.
    The app's secret is stored sealed with the TOTP key file; with a
    wrong or missing key the code page says so and nobody gets past it
    (recovery codes still work).
  - Officers and viewers stay signed in for 30 days without use (90 at
    most); an administrator past the code step for 2 hours without use
    (12 at most).
  - **My page** (`/me`) lists an officer's upcoming positions and his
    own contact details, and has "Sign out on every device". It also
    lists the services he leads, and for a viewer the day-of views open
    now.
  - **Lineups** (`/lineup`, and `/lineup/{service}` for one): every
    published lineup that hasn't started, names only, one line per
    position with its trays and guide. Officers, pastors, viewers and
    administrators see them; a deacon sees an evening service only if he
    serves in it or leads it. An elder or deacon taps Claim beside an
    open morning position, then "Yes, I'll take it" (2 taps; confirmed
    at once, and emailed his guide with a release link), until the
    deadline. If someone was first he sees "filled" and can stand by
    instead. "Stand by for this service" and "Withdraw from standby" are
    one button each. Confirming and releasing stay with the emailed
    links. My page, the assignment email, the standby invitation and the
    viewers' lineup emails link here.
  - **Day-of view** (`/day/{service}`): from the deadline until midnight
    at the end of the service day, the service's day-of lead (and any
    administrator) sees every position with the man, his status and his
    phone, and the standby list in sign-up order with Call and Text
    buttons that open the phone's own apps. On the day he taps Here as
    each man arrives (the marks are deleted after the day). Change beside
    a position, then a man, reassigns it; Put in a position beside a
    standby man, then a position, moves him in. On the day that is 2
    taps and nobody is emailed (tell them in person; the man moved in is
    confirmed and checked in); before the day the men are emailed after
    a confirmation page. Viewers see the page with names only; other
    officers can't open it. The lead's deadline email links to it.
    Deactivating someone or removing a role signs them out at once.
  - A lost phone: another administrator resets the app from the Roles
    screen. For the last administrator, run this on the server:
    `go run ./cmd/lineup totp reset admin.avery@example.org`. The next
    sign-in sets the app up again.
- Admin screens: <http://localhost:8080/admin>, for a signed-in
  administrator past the app code. Every form carries the session's form
  token, and form posts from other sites are refused. Changes are
  recorded under the administrator who made them. They hold:
  - **Lineups:** how many alerts are open, whether messages are paused
    (with a Resume button), each service's next scheduled job, its
    standby list and the positions being offered. Each service links to
    its own page for changing the lineup by hand:
    - Choose a position to place a man in it (if open), replace him,
      remove him, or mark him confirmed on his behalf. Only an active
      elder or deacon who is available and not already serving can be
      placed; men on standby are listed first. Each position shows its
      history: every change, when and by whom.
    - In a published lineup the man placed is emailed his position with
      confirm and release links, and the man removed is emailed that he
      no longer serves (no links) and his old links stop working.
      Removing or replacing first shows who will be told. A removed
      man's position is offered in tiers, never back to him; a
      replacement simply takes it. After the deadline nothing is
      offered, and the day-of lead is emailed the change.
    - Each man on standby can be moved into an open position in one
      step: he is placed, emailed, and taken off standby, and the
      position's offers stop.
    - Morning drafts can be changed too, telling nobody; rebuilding
      drafts from the rosters undoes those changes. Evening drafts
      change only through the Evening screen, and a pastor's position
      only through his entry. Placing an elder by hand in an evening
      lineup doesn't change the rotation order.
    - Nothing can be changed here once the service starts; on the day,
      changes are made on the day-of view.
  - **Officers:** add and edit officers (name, office, team, email,
    mobile), and download the list as a spreadsheet (CSV). An officer's
    office and team can't change while he is on a base roster or holds
    an upcoming position.
  - **Deactivate an officer:** a page first shows what will happen. Then
    his upcoming positions are opened and offered in the usual tiers (or,
    after the deadline, sent to the administrator and the day-of lead),
    he leaves standby, his links stop working, he receives nothing more,
    and he stops being a day-of lead. An alert lists what was done.
  - **Staff:** people who aren't officers, by name and email.
  - **Roles:** administrators (officers or staff) and viewers (staff
    only). The last active administrator can't be removed.
  - **Day-of leads:** the default lead and each upcoming service's own.
  - **Rosters:** each team's base roster, both service lists on one
    page, and the REs' home positions, which appear in all four lists.
    Choosing Vacant or No home position takes a man off, so his office
    or team can then change. A roster change reaches lineups generated
    afterwards; drafts already generated have a button to rebuild them,
    and published lineups never change.
  - **Unavailability:** an elder or deacon who can't serve some services
    for a time: a date range (one date for a single service) and any of
    1st service, 2nd service and evening (Maundy Thursday counts as
    evening). Lineups generated while it applies leave his position
    open, and the Lineups page says why. His positions in drafts open
    at once. If he holds a published position or is on standby, a page
    first shows what will happen; then each position is released as if
    he had released it himself (offered in tiers, or after the deadline
    sent to the administrator and the day-of lead), he leaves those
    standby lists, his links for them stop working, and he gets one
    email saying what was released. While it applies he isn't offered
    positions or invited to stand by in those services. Removing it
    puts him back in drafts where his place is still open. Each entry
    is deleted the day after it ends. His officer page lists his
    entries too.
  - **Calendar:** twelve months of dates, each marked as by the rule,
    changed, added or cancelled, with its lineup's state. Move, retime
    or cancel any date, add one, or put it back on the rule; enter each
    year's Ligonier Sunday. A change to a published lineup shows who
    will be told before anything happens. Confirmed, the lineup is
    cancelled, each man serving or on standby is emailed that it was
    cancelled or moved, his links stop working, and a moved date's
    lineup is drawn up afresh from that month's roster.
  - **Evening:** each evening service's preacher (a pastor, or a guest,
    whose name isn't kept) and the pastors present, and the rotation
    order of ruling elders. The pastors present, other than the
    preacher, serve Lakeside (transept, side, center, as confirmed and
    without emails); elders are picked from the top of the order for
    the rest, Wayside first, skipping anyone unavailable, who keeps his
    place. Deacon assistants are shown as arranged by the on-duty
    deacon team. The draft is picked again whenever the entry, the
    order or someone's unavailability changes, and once more at
    publishing. Two days before publishing, if nothing is entered, each
    administrator is emailed and alerted; at publishing the lineup is
    held back, and entering it later publishes it at once. After the
    service day, the elders then serving who were checked in move to the
    bottom of the order (if nobody was checked in, every elder serving
    moves). The order page sets anyone's place; a new elder joins at the
    bottom, and a deactivated one keeps his place for when he returns.
    Once published, the entry can still be changed until the service
    starts: the page first shows each position that changes and who is
    emailed. A pastor added takes the spot of the elder picked last, who
    is told he's no longer needed and keeps his place in the order; a
    pastor removed (or deactivated) frees a spot for the next elder in
    the order, who is emailed his position (or, with nobody to pick, it
    is offered in tiers). After the deadline the day-of lead is emailed
    the changes too. With four pastors serving, the page asks which one
    doesn't. An open position in a published evening lineup can be
    given to a deacon, who is emailed his position like anyone else;
    deacons are never invited, offered or able to claim evening
    positions themselves. When a lineup publishes, the administrator is
    alerted if its day-of lead is unavailable for it.
  - **Print:** each date's final lineup, one sheet per service, names
    only (`/admin/print/2027-01-03`, linked from Lineups and each
    service's page). Print it from the browser.
  - **Guides:** every position guide part: the four shared parts (the
    morning stack's steps, position 10, the evening service, standing
    by) and each position's own part. Edit one as plain text, with a
    blank line between paragraphs and lines starting `1.` or `- ` for
    steps and bullets, or reset it to Lineup's text.
  - **Roles:** besides administrators and viewers, the staff record of
    the restricted mailbox that receives the fallback packet. Each
    administrator's authenticator app can be reset from here.
  - **Alerts:** open alerts by kind, each marked seen on its own or with
    the rest of its kind, and the latest seen. An email that fails for
    good (after its retries) raises an alert naming who it was for and
    what it was about, never the address. Each administrator is emailed
    the open alerts once a day (`alert_digest_at`, 7:00 am), if any
    were raised since the last one.
  - **Settings:** when lineups publish, remind and freeze, the default
    service times, how far ahead drafts are generated, the alert email's
    time, how long the audit log is kept, and `records_days` (below),
    saved together and checked
    as a whole; and the switch that pauses all outgoing messages.
    Services already generated keep their times.
  - **Audit log:** every change to people (including unavailability),
    roles, leads, rosters, the calendar, evening entries, the rotation
    order, settings and guides (never the guide text),
    kept 12 months (`audit_months`), with names but never contact
    details. `go run ./cmd/lineup audit` lists it too.

  How the screens are built, for anyone adding one, is in
  [docs/ADMIN-UI.md](docs/ADMIN-UI.md).

Publishing also emails a standby invitation to each officer who could
stand by for a service he isn't serving in. Its link puts him on the
standby list (up to 3 for a morning service, 2 for an evening one, which
is for elders only), and his confirmation has a link to withdraw.

When a man releases a position, it is offered by email, with a claim
link, in tiers: first that service's standby men, then 24 hours later
the on-duty deacons, then the off-duty deacons (for an evening service,
every available elder not already serving). Within 72 hours of the
service the waits shorten to 4 hours. The first to claim it gets it,
confirmed, and later claimers see "filled". Any elder or deacon may
also claim an open morning position from the lineup page without an
offer. `serve` moves offers on to
the next tier every minute. A position vacant at publishing goes through
the same tiers.

At the deadline the lineup freezes: offers and claims stop. A release
after that goes by email to the administrator and the day-of lead
instead, and the page asks the man releasing to phone the lead, with a
tap-to-call button.

The database is `lineup.db` in the current directory (git-ignored). Delete
it to start over. Run `go run ./cmd/lineup help` for commands and the
`LINEUP_*` settings.

### Loading the real officer list

The real officers are loaded once, on the server, from a spreadsheet
saved as CSV (OFF-10). The file holds everyone's contact details: never
put it in this repository, and delete it after the load.

The first row holds the headings, in any order: `Name`, `Office`,
`Team`, `Active`, `Email`, `Mobile`. `Team`, `Active` and `Mobile` may be
left out, and any other column is refused.

- `Office` is `TE`, `RE` or `Deacon`; `Team` is `A` or `B`, for deacons
  only.
- `Active` is `yes` or `no`; blank means yes.
- `Mobile` is a 10-digit number in any usual form, or blank.
- Every officer needs a name and an email address that nobody else has.
- Save it as "CSV UTF-8". The Officers screen's download has the same
  columns and loads into a new database, once anyone whose contact
  details were deleted is taken out.

Do this more than 14 days before the next Communion. `serve` generates
each lineup 14 days ahead and publishes it 10 days ahead on its own, and
with no rosters entered, every position in it is open. Drafts can be
rebuilt from the rosters, but a published lineup can't: you would have to
fill it by hand on the Lineups screen.

In order:

1. Copy the file to the server, readable only by the `lineup` user
   (`chmod 600`).
2. `lineup pause`, so that nobody is emailed until everything is entered.
   This holds messages only: lineups are still generated and published.
3. `lineup officers check FILE` lists every problem by line and column
   and changes nothing. When it finds none, `lineup officers import FILE`
   loads everyone, or no one if anything is wrong. It is refused once
   Lineup has any officer.
4. `lineup admin EMAIL` makes one of them the first administrator, or
   `lineup admin -name "NAME" EMAIL` adds a staff member as one. He signs
   in as usual: sign-in emails go out while messages are paused.
5. Delete the file, and any other copies.
6. On the admin screens, enter the staff and roles, both base rosters,
   the home positions, the rotation order (it starts in the file's order)
   and the day-of lead. Rebuild any draft lineups and check them.
7. `lineup resume`, or the pause switch on the Settings screen. Messages
   held since step 2 are sent then, so first check on the Lineups screen
   that nothing was published with its positions open.

`lineup admin` works at any time, and is the way back in if the only
administrator can't sign in. Each load and grant is in the audit log.

### Records and backups

`serve`'s daily sweep deletes what Lineup must not keep, after
`records_days` (a setting, default 30, at most 30):

- each service, whatever its status, `records_days` after its date, with
  its lineup, history, links, offers, standby list, check-ins and jobs,
  and its evening entry once no service uses it (REC-2);
- the email and mobile of each officer or staff member deactivated
  `records_days` ago, with his authenticator app; his name, office and
  place in the evening rotation stay, and the audit log records the
  deletion without the values (REC-3). Reactivating him needs a new
  email first;
- sent, failed and skipped messages, seen alerts and backup records
  older than `records_days`.

Only the evening rotation order is kept permanently.

Backups (NFR-3) are encrypted with AES-256-GCM and a key file, using the
standard library only:

```sh
# Once: make the key, readable by you only. Keep a copy in the
# break-glass envelope: without it no backup can be restored.
go run ./cmd/lineup backup keygen -key backup.local.key
# Nightly: snapshot, check, encrypt into backups/ (git-ignored), and
# delete local backups older than records_days.
LINEUP_BACKUP_KEY_FILE=backup.local.key go run ./cmd/lineup backup
# Restore into a new database and check it; the live one is untouched.
go run ./cmd/lineup restore -key backup.local.key -backup backups/lineup-<time>.db.enc -to restored.db
```

Each run is recorded. A failed backup raises an alert; so does no
successful backup for 26 hours, and each quarter a reminder to test a
restore. On the server a systemd timer runs the backup, and the upload
to S3 in a second region with a 30-day lifecycle rule is set up at
deployment (Stage 8). A sketch, with placeholders:

```ini
# /etc/systemd/system/lineup-backup.service
[Service]
Type=oneshot
User=lineup
EnvironmentFile=/etc/lineup/env
ExecStart=/usr/local/bin/lineup backup
# ExecStartPost: upload the new file off-site (Stage 8).

# /etc/systemd/system/lineup-backup.timer
[Timer]
OnCalendar=*-*-* 03:00
Persistent=true
[Install]
WantedBy=timers.target
```

### Heartbeat and logs

In-app alerts cover a job that fails, runs late or is skipped. An
outside heartbeat check (NFR-10) covers the case where nothing runs at
all. It uses two checks on a free monitoring service such as
healthchecks.io. The account is registered to the church role address
(NFR-5) and its email alerts go to the administrator. Setting it up is
part of the runbook (Stage 8).

| Check  | Pinged by                                                                     | Expect                                         |
| ------ | ----------------------------------------------------------------------------- | ---------------------------------------------- |
| jobs   | `serve`, after each scheduler tick that succeeds, at most every 5 minutes     | period 5 minutes, grace 30 minutes             |
| backup | `lineup backup`: its URL when done, `<url>/fail` when it fails                | daily, on the timer's schedule; grace 2 hours  |

The ping URLs come from the environment only, never a flag or this
repository. Anyone holding one can fake a heartbeat:

```sh
# In the server's env file (Stage 8), beside the other settings:
LINEUP_HEARTBEAT_URL=https://<ping service>/<uuid>
LINEUP_BACKUP_HEARTBEAT_URL=https://<ping service>/<uuid>
```

When a variable is unset (as in development), nothing is pinged: `serve`
logs "heartbeat off" once at start, and `lineup backup` prints one line.
A ping times out after 10 seconds and isn't retried. If it fails, a
warning is logged without the URL; the job or backup carries on and its
exit status doesn't change. When pings stop, the service raises the
alarm.

Logs go to standard error (journald, under systemd), as `slog` text:

- **Info:** start and stop, the heartbeat and bounce reports on or off,
  each job done, each message sent (id and kind), each bounce or
  complaint recorded (kind, message id, person), sign-in, the app step and sign-out, and
  what the sweep moved on or deleted (counts, only when there are some).
- **Warn:** a job late, missed or to be retried, a send to be retried,
  a message not sent because email to the person is stopped, too many
  wrong codes, sign-in requests limited, a failed heartbeat ping, and an
  SNS post refused (with the reason in a word) or a report that matched
  no message.
- **Error:** a job or send that failed for good, a failed tick, and a
  request or page that failed (by route, never by path).

Log lines name people only by reference (`staff:1`, `officer:3`), never
by name, email or number. They hold no tokens, keys or ping URLs, and
no IP addresses. As a safety net, the logger replaces anything that
looks like an email address, a phone number or a link token (for
example in a mail server's error) with `[email]`, `[phone]` or
`[token]`. There's no access log. Keep Caddy's off too, because paths
hold link tokens.

On the server, journald keeps logs 30 days at most (REC-2, REC-3), set
by the runbook. A sketch:

```ini
# /etc/systemd/journald.conf.d/lineup.conf
[Journal]
MaxRetentionSec=30day
SystemMaxUse=500M
```

### Bounce reports

Amazon SES accepts a message, then may report later that it bounced or
was marked as spam. Lineup takes those reports in and alerts them like a
failed send (NOT-9):

1. SES publishes bounce and complaint notifications for the sending
   identity to an SNS topic.
2. SNS posts each one over HTTPS to `POST /sns/ses` on Lineup (through
   Caddy, like every other page).
3. Lineup checks the post: the topic in `LINEUP_SES_TOPIC_ARN`,
   signature version 2, a signing certificate from
   `sns.<region>.amazonaws.com` that chains to a trusted root, and a
   timestamp within an hour. Anything else gets a 400.
4. The report finds its message by the SES message ID, which the SMTP
   sender keeps from SES's reply when it sends. The message is marked
   bounced, not delivered (a soft bounce) or marked as spam, and the
   next sweep raises the "Messages not sent" alert (and the daily
   alert email), naming the person and the kind of message, never the
   address.
5. A permanent bounce or a complaint also stops email to that person:
   later messages fail at once without being sent, and are alerted too.
   The person's page shows "Email stopped". Changing the address clears
   it, as does **Resume email** on that page (both go in the audit log).
   SES's own suppression list may still hold the address; removing it
   there is a runbook step.

A report that matches no message (sent too long ago, say) is only
logged. Repeating a post changes nothing. A subscription confirmation
from the topic is accepted automatically.

The topic's ARN holds the account ID, so it comes from the environment
only. Unset (as in development), the route answers 404 and `serve` logs
"bounce reports off".

```sh
# In the server's env file (Stage 8):
LINEUP_SES_TOPIC_ARN=arn:aws:sns:<region>:<account>:<topic>
```

The runbook (Stage 8) sets up the SES identity's notifications, the
topic, the HTTPS subscription, and its delivery policy: retries for
about an hour, since older posts are refused. Lineup needs no AWS
credentials for this, and no AWS library: the checks use Go's standard
library.

### Secrets on the server

Every secret is either in one environment file or in a key file, never
in a flag (flags show in the process list), a log or this repository
(NFR-14). Each is held by the church (NFR-5):

| Secret                                   | Where                                                                    | Break-glass envelope       |
| ---------------------------------------- | ------------------------------------------------------------------------ | -------------------------- |
| SMTP user and password (SES)             | `LINEUP_SMTP_USER`, `LINEUP_SMTP_PASSWORD` in `/etc/lineup/env`          | the AWS account's sign-in  |
| Heartbeat ping URLs                      | `LINEUP_HEARTBEAT_URL`, `LINEUP_BACKUP_HEARTBEAT_URL` in `/etc/lineup/env` | the monitoring account's   |
| SES topic ARN                            | `LINEUP_SES_TOPIC_ARN` in `/etc/lineup/env`                              | —                          |
| Backup key                               | a file owned by `lineup`, 0600; its path in `LINEUP_BACKUP_KEY_FILE`     | **yes**, a copy of the key |
| TOTP key (seals authenticator secrets)   | a file owned by `lineup`, 0600; its path in `LINEUP_TOTP_KEY_FILE`       | no (see below)             |

`/etc/lineup/env` is owned by root, mode 0600, and read by systemd
(`EnvironmentFile=`), so the service sees the values but its user can't
read the file. Lineup refuses a key file its group or others can read,
and never writes a new key over an existing file. A sketch, with
placeholders (the real units are set up in Stage 8):

```ini
# /etc/lineup/env  (root:root, 0600)
LINEUP_DB=/var/lib/lineup/lineup.db
LINEUP_BASE_URL=https://<lineup host>
LINEUP_TRUSTED_PROXY=127.0.0.1
LINEUP_SMTP_ADDR=email-smtp.<region>.amazonaws.com:587
LINEUP_SMTP_USER=<SES SMTP user name>
LINEUP_SMTP_PASSWORD=<SES SMTP password>
LINEUP_BACKUP_KEY_FILE=/var/lib/lineup/keys/backup.key
LINEUP_TOTP_KEY_FILE=/var/lib/lineup/keys/totp.key
LINEUP_HEARTBEAT_URL=https://<ping service>/<uuid>
LINEUP_BACKUP_HEARTBEAT_URL=https://<ping service>/<uuid>
LINEUP_SES_TOPIC_ARN=arn:aws:sns:<region>:<account>:<topic>

# /etc/systemd/system/lineup.service
[Service]
User=lineup
EnvironmentFile=/etc/lineup/env
ExecStart=/usr/local/bin/lineup serve
Restart=on-failure
```

**SMTP.** With `LINEUP_SMTP_USER` and `LINEUP_SMTP_PASSWORD` set (both
or neither, or `serve` won't start), Lineup signs in to the SMTP server
and sends the credentials only after STARTTLS with a certificate the
system trusts; a server that doesn't offer STARTTLS gets nothing, unless
it is on the same machine. `serve` logs "smtp auth on (STARTTLS
required)" or "smtp auth off", never the user name or password. A
refused sign-in is logged with its code only.

**The TOTP key.** Administrators' authenticator secrets are sealed in
the database with AES-256-GCM and this key, each bound to its person,
so the database or a backup alone can't make codes. `serve` won't start
without it. If some apps were sealed with another key, `serve` starts
and logs an error with their number, and those administrators see a
page saying their app can't be checked. The key isn't in the envelope:
losing it costs each administrator setting up the app again.

Rotating each secret:

- **SMTP credentials:** make a new SMTP user in SES, put it in
  `/etc/lineup/env`, restart `lineup`, check a message goes, then delete
  the old user.
- **Ping URLs:** make new checks (or regenerate the URLs), edit the env
  file, restart.
- **Backup key:** `lineup backup keygen -key NEW`, point
  `LINEUP_BACKUP_KEY_FILE` at it. Keep the old key, and its envelope
  copy, until the last backup made with it is older than `records_days`;
  restore those with `-key OLD`.
- **TOTP key:**

  ```sh
  lineup totp keygen -totp-key /var/lib/lineup/keys/totp-new.key
  lineup totp rekey -new-key /var/lib/lineup/keys/totp-new.key  # all apps, or none
  # point LINEUP_TOTP_KEY_FILE at the new file, restart lineup, delete the old file
  ```

- **TOTP key lost** (or a restore onto a new server): `lineup totp
  keygen`, then `lineup totp reset EMAIL` for each administrator; each
  sets up the app at his next sign-in.

### Keeping it patched

GitHub Actions (`.github/workflows/ci.yml`) run gofmt, `go vet`, the
tests with the race detector, `govulncheck` and gitleaks (the whole
history) on every push and pull request, and every Monday. The weekly
run uses the latest Go patch release, so a newly published vulnerability
in Go or a module fails it with no code change. GitHub emails a failed
scheduled run to whoever last changed its schedule line, so that should
be the church's account (Stage 8). Dependabot (`.github/dependabot.yml`)
proposes Go module and action updates weekly, one pull request each;
nothing merges on its own. The actions are pinned by commit.

Before each deploy, and when GitHub reports a finding:

```sh
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
```

A finding names the module or Go release to move to: update it
(`go get module@version`, or a newer Go), run the tests, deploy.

### Tests

```sh
go test ./...
# Also send a real message to Mailpit:
LINEUP_MAILPIT=localhost:1025 LINEUP_MAILPIT_API=http://localhost:8025 go test ./internal/outbox -run Mailpit
```

One outbox test listens briefly on this machine's LAN address, to check
that SMTP credentials never go to a server off the machine without TLS;
it is skipped where there is none.

### Pre-commit hook

After cloning, turn on the tracked pre-commit hook, which runs
[gitleaks](https://github.com/gitleaks/gitleaks) on every commit using
the rules in `.gitleaks.toml` (secrets, plus email addresses and phone
numbers):

```sh
git config core.hooksPath .githooks
```

## Privacy and security

This repository is public. It must never contain personal data or secrets:

- No real names, email addresses or phone numbers, in code, tests,
  fixtures, screenshots or docs. Use invented names.
- No credentials, keys, server addresses or account identifiers. Local
  configuration belongs in git-ignored files.

To report a security concern, please use GitHub's private vulnerability
reporting for this repository rather than opening a public issue.

## Contributing

Lineup is built for one congregation's needs and is maintained by the
church. Outside contributions aren't being accepted at this time, but
you're welcome to fork it under the license below.

## License

[MIT](LICENSE). Copyright © Saint Andrew's Chapel.
