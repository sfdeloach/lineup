# Lineup — Stage 4 Decision Record

Decided: 2026-11-27, by the Church Administrator. Status: **accepted**.

Companion to [`SPEC.md`](../SPEC.md) and [`REQUIREMENTS.md`](../REQUIREMENTS.md).

> **Public document.** Account details, the people who hold emergency access, and other continuity arrangements are kept privately by the church and must never be committed to this repository.

---

## 1. Summary

| Area                   | Decision                                                                                                                                 |
| ---------------------- | ---------------------------------------------------------------------------------------------------------------------------------------- |
| Solution               | **Build our own.** Planning Center Services and Breeze rejected.                                                                         |
| Messaging              | **Email only.** Texting deferred to Later; the design keeps it easy to add.                                                              |
| Post-deadline releases | Email to the administrator and day-of lead, plus a prompt to phone the day-of lead.                                                      |
| Administrators         | One at launch; more can be added without code changes.                                                                                   |
| Continuity             | If Lineup can't be maintained, the church reverts to its email process using a fallback packet that Lineup keeps current outside itself. |
| Email delivery         | Amazon SES, from a church role address.                                                                                                  |
| Hosting                | AWS Lightsail Micro (1 GB, $7/month) in a church-owned AWS account.                                                                      |
| Stack                  | Go (standard library), html/template, HTMX, SQLite, Caddy, systemd.                                                                      |
| Code                   | This public repository. MIT license, copyright Saint Andrew's Chapel.                                                                    |
| Running cost           | About $7–8/month against a $25 limit.                                                                                                    |

---

## 2. Options compared

Scored against the 94 Musts in the Stage 3 requirements, from vendor documentation and pricing checked in November 2026 (not a trial).

|               | Build                                                                             | Planning Center Services                                                                                                                  | Breeze                                                                                                          |
| ------------- | --------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------- |
| Musts not met | 0 (by design)                                                                     | about 21                                                                                                                                  | about 28                                                                                                        |
| Monthly cost  | about $7–8                                                                        | about $32, over the limit                                                                                                                 | no additional cost (existing subscription)                                                                      |
| Key gaps      | Upkeep and continuity fall on one person                                          | No timed, tiered release; no editable rotation order; no dependable automated texting; no control of retention; can't scope message links | Officer data would live in a member database the church may leave; no tiered release, rotation, or link scoping |
| Strengths     | Meets the defining Musts: tiered release, rotation, scoped links, 30-day deletion | Strongest on security and continuity; vendor-run                                                                                          | Already paid for; texting included                                                                              |

**Why build:** it is the only option that meets the Musts that define Lineup, it fits the budget, and it keeps officer data independent of any member database.

**The case for Planning Center:** it is better on continuity and security. It would be the right choice if the church were willing to simplify the process to fit it.

**Cost of changing course later:** low. The data is small. Moving to another tool means exporting to a spreadsheet (OFF-10) and importing. Providers can be swapped in hours; the app is one binary and one SQLite file.

---

## 3. Continuity

- There is no code-level backup for this software. If it can't be maintained, the church reverts to its email process, run by any elder.
- Lineup keeps a **fallback packet** current outside itself (NFR-13): officers with contacts, both base rosters, upcoming lineups with fill status, and the evening rotation order, as a printable document and a spreadsheet. It is delivered to a restricted church mailbox and refreshed weekly and on publish or freeze. Copies older than 30 days are deleted.
- A one-page "Run Communion by email" guide accompanies the packet.
- The church keeps emergency account access privately, sealed.

---

## 4. Messaging: email only, texting deferred

Today's process is almost entirely email. Texting's setup friction (carrier registration, consent records, policy pages) and cost aren't justified yet.

- **Requirements affected:** NOT-5, NOT-10 and NOT-12 are Later. CRC-7 uses email plus a phone prompt. ACC-5 confirms releases by email. ACC-6 uses an authenticator app.
- **Known weak point:** the last 48 hours before a service. Mitigations: CRC-7's prompt to phone the day-of lead, the day-of check-in view, and the standby list with tap-to-call.
- **Design seams so texting can be added without rework (NOT-13):**
  1. Notices are composed independently of the channel; a channel-selection function chooses email today.
  2. An outbox table records channel, status, a unique send key and the provider's message ID. Texting later is a second sender on the same outbox.
  3. Templates are per notice and per channel.
  4. Action links are short (`/a/<22-character token>`).
  5. Mobile numbers are stored in E.164 format and checked on entry.
- **Estimated cost to add later:** about 15–25 hours of code, plus carrier verification time; running cost would rise by about $3–4/month.

---

## 5. Stack

| Layer          | Choice                                                                                                                                                                                                            | Reason                                                                                                                | Rejected                                                                    |
| -------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------- |
| Language       | Go                                                                                                                                                                                                                | Standard library covers HTTP, escaped templates and crypto; one static binary; compatibility promise keeps upkeep low | Python/Django (runner-up), Rust, Node, Java                                 |
| Web            | Standard library routing, `html/template`, HTMX bundled in the binary                                                                                                                                             | No JavaScript build step, few dependencies, easier handoff                                                            | Chi + Templ                                                                 |
| Database       | SQLite in WAL mode, pure-Go driver, migrations embedded                                                                                                                                                           | One file, simple backups, transactions make "first claim wins" (CRC-8) straightforward, no database server            | Postgres, Redis                                                             |
| Scheduled jobs | In-process scheduler over a jobs/outbox table with unique send keys; catches up after downtime; time-zone data embedded                                                                                           | NFR-7, CAL-7                                                                                                          | cron                                                                        |
| Proxy and TLS  | Caddy                                                                                                                                                                                                             | Renews certificates on its own                                                                                        | Nginx + certbot                                                             |
| Process        | systemd service                                                                                                                                                                                                   | Fewest moving parts for one Go binary                                                                                 | Docker Compose (narrowly); Lightsail container service (no persistent disk) |
| Hosting        | AWS Lightsail Micro: 1 GB, 2 vCPU, 40 GB disk, Ubuntu LTS                                                                                                                                                         | One account for server, email and backups; flat pricing                                                               | DigitalOcean, EC2, Hetzner                                                  |
| Email          | Amazon SES with DKIM and a custom MAIL FROM subdomain (Stage 7: bounce and complaint reports through SNS to a signed HTTPS route, verified with the standard library; no AWS SDK and no AWS credentials on the server for it)                                                                                                                                                             | Pennies a month; bounce reports built in                                                                              | Microsoft 365 Graph, Postmark, Resend                                       |
| Sign-in        | Single-use emailed sign-in links; per-action tokens (hashed at rest, single-use, scoped, expiring, revocable); changes only on a form submission, never on opening a link; administrator TOTP with recovery codes (Stage 7: secrets sealed with AES-256-GCM and their own key file) | ACC-4, ACC-5, ACC-6; email scanners that pre-open links can't release positions                                       | SMS codes; passkeys (Later)                                                 |
| Backups        | Nightly SQLite snapshot (`VACUUM INTO`), encrypted with AES-256-GCM and a key file (Stage 7: the standard library instead of `age`, so no dependency), stored in S3 in a second region, auto-deleted after 30 days; quarterly restore test                                                                | NFR-3, REC-2, REC-3                                                                                                   | Provider snapshots                                                          |
| Monitoring     | Outside heartbeat check for scheduled jobs and backups (Stage 7: two checks on a free service, pinged by `serve` after good ticks and by `lineup backup`), plus server alarms and job-failure emails                                                                                                                 | NFR-10                                                                                                                | Server alarms alone                                                         |
| CI             | GitHub Actions: tests, `go vet`, `govulncheck`; Dependabot; gitleaks; secret scanning with push protection (Stage 7: on push, pull request and weekly; actions pinned by commit; `govulncheck` and gitleaks run as pinned tools, not dependencies) | NFR-14                                                                                                                | —                                                                           |
| Deploy         | Script run from the administrator's machine. No deploy credentials stored in GitHub.                                                                                                                              | Keeps server credentials out of the repository host                                                                   | Deploying from Actions                                                      |

---

## 6. Repository rules (NFR-14, NFR-15)

- **Never commit real data.** No officer names, emails or phone numbers, in fixtures, seeds, tests, screenshots or docs. Use invented names ("Elder Able," "Deacon Baker").
- **Never commit secrets or infrastructure identifiers.** Keep keys, tokens, server addresses, account IDs and bucket names in local, git-ignored config.
- `.gitignore` covers `*.db`, `*.db-*`, `.env*`, backups and exports.
- gitleaks runs on every commit; GitHub secret scanning with push protection is on.
- **If something leaks, treat it as permanently public.** Rotate the credential immediately; don't rely on rewriting history.
- License: MIT, copyright Saint Andrew's Chapel.

---

## 7. Running cost (checked November 2026)

| Item                                  | Monthly        |
| ------------------------------------- | -------------- |
| Lightsail Micro (1 GB, IPv4 included) | $7.00          |
| Amazon SES (about 500 emails)         | under $0.10    |
| S3 backup storage                     | pennies        |
| Heartbeat monitoring                  | $0 (free tier) |
| **Total**                             | **about $7–8** |

---

## 8. Upkeep estimate (information only)

- Initial build through hardening: about 100–160 hours.
- Steady state: about 2–3 hours/month (dependency updates and `govulncheck`, alerts, quarterly restore test, occasional provider changes, OS upgrades about every two years).

---

## 9. Later

- A second administrator.
- Text messaging (NOT-5, NOT-10, NOT-12).
- Passkeys for sign-in.
