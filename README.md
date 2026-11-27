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

- [Specification](docs/SPEC.md): context, roles, decisions
- [Requirements](docs/REQUIREMENTS.md): numbered, testable requirements
- [Decision records](docs/decisions/): solution and stack choices

## Stack

Go (standard library, `html/template`), HTMX, SQLite, Caddy and systemd,
hosted on AWS Lightsail, with email through Amazon SES. See
[the Stage 4 decision record](docs/decisions/0001-stage-4-solution-and-stack.md)
for the reasons behind each choice.

## Development

Setup instructions will be added as the first working version is built.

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
