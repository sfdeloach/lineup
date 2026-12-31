# Lineup — notes for Claude Code

Read before any work:

- docs/STAGES.md — the overall plan (8 stages) and current progress; work follows it
- docs/SPEC.md — context, roles, decisions (authoritative)

Look up as needed:

- docs/REQUIREMENTS.md — numbered requirements; before changing a behavior, find the IDs it touches and read them in full; cite IDs in commits and tests
- docs/decisions/ — solution and stack decisions; read before any stack or dependency choice

Rules:

- Go standard library first. Stack: net/http, html/template with plain HTML forms and no JavaScript, SQLite (pure-Go driver), systemd + Caddy. Ask before adding a dependency, HTMX included (docs/ADMIN-UI.md, "HTMX").
- Never use real names, emails or phone numbers anywhere in this repo (NFR-14). Use invented officers ("Elder Able", "Deacon Baker").
- Never commit secrets, server addresses, account IDs or bucket names. Local config lives in git-ignored `*.local.*` or `.env` files.
- Opening a link never changes state; changes happen only on POST (ACC-5).
- Email only for now; all sends go through the outbox (NOT-13).
- Small steps, one feature at a time (Stage 6 in docs/STAGES.md): plan, build, test, then stop for review before committing.
