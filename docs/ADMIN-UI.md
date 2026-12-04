# Admin screen conventions

How Lineup's admin screens are built, so each new one works the same way.
Set in Stage 6 with the people-and-roles screens (officers, staff,
roles, day-of leads, audit log), and followed by the rosters,
calendar, unavailability, evening, lineup override, settings, alerts,
guides and print screens, and in Stage 7 by the sign-in pages, My
page, the day-of view and the lineup pages.

## Where things live

| What                        | Where                                                        |
| --------------------------- | ------------------------------------------------------------ |
| The change and its audit    | `internal/admin`: one function per change, one transaction   |
| Routes, middleware, helpers | `internal/web/admin.go`                                      |
| Handlers                    | `internal/web/admin_*.go`, one file per area                 |
| Shared template parts       | `internal/web/templates/admin-parts.html`                    |
| Pages                       | `internal/web/templates/<page>.html`, parsed with the layout |
| Styles                      | `internal/web/static/app.css` (one file, no build step)      |

## Routes

- `GET /admin/<things>` lists; `GET /admin/<things>/new` is the add form;
  `GET /admin/<things>/{id}` is the edit form.
- `POST /admin/<things>` adds; `POST /admin/<things>/{id}` saves;
  `POST /admin/<things>/{id}/<verb>` does one action (deactivate, revoke).
- **Opening a page never changes anything** (ACC-5). Every change is a
  POST from a form.
- Every admin route is registered through `adminRoute`, which wraps it
  in `adminOnly`. Nothing under `/admin` is registered any other way.
- Add the page to the nav in `admin-parts.html`. Every screen should be
  one or two clicks from any other.

## Guards (Stage 7)

`adminOnly` (`internal/web/session.go`) applies, in order:

1. `http.CrossOriginProtection` (standard library): a POST that another
   site's page sends from the same browser is refused, using the
   `Sec-Fetch-Site` and `Origin` headers.
2. A signed-in session (`signedIn`). Someone not signed in is sent to
   `/signin?next=<the page>` (303), and comes back to it afterwards.
   Who he is and his roles are read again on every request, so
   deactivating him or removing a role takes effect at once.
3. On a POST, the session's form token (CSRF): every form has
   `{{template "csrf" .}}`, which writes a hidden `csrf` field, and a
   POST without the right one is refused (403). It covers older
   browsers that send neither header step 1 reads. `renderAdmin` takes
   the token from the request and puts it on `Page`; handlers never set
   it. A shared template part that holds a form gets it passed in (see
   `grantList` and `rebuildData`).
4. The administrator role, or a 403 page; and the authenticator-app
   step passed in this session, or a 303 to `/signin/code` (or
   `/signin/enrol` the first time).
5. The actor for the audit log is the signed-in person (`staff:1`,
   `officer:3`), shown by name.

`adminRoute` also notes each pattern, so the ACC-1 route table test
(`acc1_test.go`) tries every admin route as every role. A route added
any other way fails that test.

The **day-of view** (`/day/...`, `internal/web/day.go`) goes through
`dayRoute`, which wraps it in `dayGuard` after steps 1 to 3: the
service's day-of lead acts; an administrator acts after step 4's app
step; a viewer may open the pages but every POST is refused (403);
anyone else gets a 403. The ACC-1 test checks these as its route kind
`day`. Its pages are account pages (no admin nav), built for a phone in
one hand: a button for each choice instead of a select, so a change is
two taps on the day.

The **lineup pages** (`/lineup`, `/lineup/{service}/...`,
`internal/web/lineup.go`) go through `lineupRoute`, which wraps them in
`lineupGuard` after steps 1 to 3: anyone who may view lineups
(officers, pastors, viewers, administrators, with no app step, since
they show names only) gets in; a service must be published, or it is a
404; and `access.SeesService` refuses a deacon an evening service he
isn't in (403). Whether a man may claim or stand by is the domain's
rule (`flow.ClaimFromLineup`, `flow.JoinStandby`), checked again on
each POST. The ACC-1 test checks these as its route kind `lineup`.
Its tables are `class="compact"`: they stay one line per position on
a phone, rather than turning into cards, so 20 positions fit a few
screens.

The sign-in pages and **My page** use the same layout and form parts,
with `account-parts.html` in place of the admin nav: they are listed in
`accountPages`. Every page shows who is signed in, with My page,
Administration (for administrators) and a Sign out button.

## Handling a form

```text
GET  → load the record → fill a Form from it → render (200)
POST → parseForm (64 KB limit, fields trimmed)
     → build the record → call internal/admin with actor(r) and s.now()
     → *check.Error?  Form.Refuse(err) → render again (422), values kept
     → a rule refused (last administrator)? → render again (409) with Page.Problem
     → other error → serverError (500)
     → success → redirect (303) to the list or record, with ?done=<key>
```

- **Validation lives in the domain packages**, never only in the page.
  `officer.Check` and `staff.Check` return `check.Problems` (field name →
  message), and `Create` and `Update` return them as a `*check.Error`.
  So do database refusals that belong to a field, such as an email
  address already in use. Messages say what to do ("Enter an email
  address, such as name@example.org.").
- **One transaction per change**, with its audit entry (`audit.Record`),
  in `internal/admin`. A refused change logs nothing.
- **After a successful POST, redirect (303).** The message on the page
  that follows comes from a fixed list (`done` in `admin.go`), keyed by
  `?done=`, so nothing a person typed travels in a URL.
- **Confirmation pages** are only for changes that are hard to undo,
  such as deactivating an officer: a GET page that says exactly what will
  happen, then one POST button. Changes that are easy to undo (a role,
  a staff member's active flag) are one button.
- **Confirming a submitted form.** When whether a change needs
  confirming depends on what was typed (a calendar change that would
  cancel a published lineup, CAL-5), the POST itself answers with the
  confirmation page (200) instead of saving. The page says what will
  happen and who will be told, carries the submitted values in hidden
  fields, and has one button that posts them again with `confirm=1`.
  The domain function works it out inside a transaction and rolls back,
  so nothing is changed or logged until then (`admin.NeedsConfirm`).
  Lineup overrides do the same for removing or replacing a man in a
  published lineup (`admin.OverrideNeedsConfirm`), since he is told.
- **A form that saves several values together**, such as Settings, saves
  all or none: the domain package checks the result as a whole and
  names the field a refusal belongs to (`settings.Problem`).
- Path patterns must not overlap: `net/http` refuses two patterns that
  both match one path with neither more specific (Ligonier Sunday lives
  at `/admin/ligonier/{year}`, not under `/admin/calendar/{key}`).
- Forms carry `novalidate`: the server's messages are the only ones, so
  they read the same on every browser.

## Templates

- A page's data struct embeds `Page` (title, nav section, done message,
  problem banner, form) and is passed as a pointer to `renderAdmin`.
- Start each page with `<h1>` and then `{{template "status" .}}`, which
  shows the done banner, the problem banner and the error summary.
- Build controls with the shared parts, never by hand:

  ```text
  {{template "input"  (field .Form "email" "Email" "email" | required | auto "email")}}
  {{template "radios" (field .Form "office" "Office" "" | required | options "TE" "Pastor" "RE" "Elder")}}
  {{template "select" (field nil "officer" "Lead" "" | key "lead-7" | choices .Officers | value .Current)}}
  ```

  A set of checkboxes is one fieldset: `{{template "checks" (checks .Form
  "services" "Services" "hint" "first" "1st service" "second" "2nd service")}}`.
  Each box is its own field, `1` when ticked; a problem goes on the
  group's name.

  Longer text is a `textarea` field, built the same way:
  `{{template "textarea" (field .Form "body" "Guide text" "" | required | hint "…")}}`.

  A select can also take labelled groups of choices (`Field.Groups`,
  shown as `<optgroup>`), such as standby men before everyone else.

  `hint "…"` adds a hint. `key` gives a control its own id when a page
  has several forms with the same field name. `mode "numeric"` sets
  `inputmode`, for a phone's number keyboard.
- Lists are `<table class="stack">` with a `<caption>`, `th scope`, and a
  `data-label` on every cell. On a phone each row becomes a labelled card.
- Contact details (ACC-7): admin pages may show emails and mobiles.
  Mobiles show as `(407) 555-0101` with a `tel:` link. No officer or
  viewer page shows either, apart from the CRC-7 call card and the
  day-of view for its own lead, which has Call (`tel:`) and Text
  (`sms:`) buttons; a viewer's day-of view shows names only (tests check
  this). Alerts and audit entries never hold them.

## Printing

A page meant for paper (the final lineup, DAY-4) uses the normal layout
and the `@media print` rules in `app.css`: the header, nav, skip link,
banners, who is signed in and anything marked `noprint` are hidden,
text is black on white, tables print as tables even where the phone
layout turns them into cards, and each `print-service` section starts a
new sheet. Paper may be left lying about, so a printed page shows names
only, never an email or phone number.

## Accessibility baseline (NFR-2)

Every admin page:

- has `lang`, a `<title>` naming the page (prefixed "Error: " when a
  form was refused), exactly one `<h1>`, and a skip link to `<main>`;
- labels every control with a visible `<label for>`, and groups radios
  in a `<fieldset>` with a `<legend>`; "required" is written as a word;
- shows each error as text beside its field ("Error: …"), marks the field
  `aria-invalid`, ties hint and error to it with `aria-describedby`, and
  lists every error at the top with links to the fields (`role="alert"`);
- announces the done message with `role="status"`;
- uses text of at least 18 px, controls at least 44 px tall, the AA
  contrast palette in `app.css`, and a visible focus outline;
- never tells anything by color alone;
- fits a 320 px screen without scrolling sideways.

`checkA11y` in `internal/web/admin_test.go` checks the structural part
(lang, title, one h1, skip link, unique ids, a label for every control,
`aria-describedby` targets) on every page the tests fetch, including
refused forms. Contrast, tap targets, the phone layout and a keyboard
run-through are checked by hand in Chrome at 375 px before each admin
feature is committed.

## HTMX

The admin screens use plain HTML forms and no JavaScript, so the
Content-Security-Policy allows no scripts at all. The lineup override
screens didn't need it: a page per service and per position keeps each
form small. If a screen ever needs HTMX:

1. Ask first: it's a dependency.
2. Vendor one pinned release as `internal/web/static/htmx.min.js`, with
   its version and SHA-256 in a comment in `web.go`, and a test that
   checks the embedded file's hash.
3. Add `script-src 'self'` to the CSP, and nothing looser: no inline
   scripts, no `unsafe-eval` (set `htmx.config.allowEval = false`).
4. Keep every screen working without it: HTMX enhances a form that
   already posts and redirects.
