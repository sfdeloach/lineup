# The stages

This is the overall plan Lineup follows, from describing the problem to handing the system over. [`SPEC.md`](SPEC.md), [`REQUIREMENTS.md`](REQUIREMENTS.md) and [`decisions/`](decisions/) are the outputs of Stages 1–4. When the work and this plan disagree, stop and decide which one changes.

## Progress

- **Stages 1–2** (current process, problem and success criteria): done; see [`SPEC.md`](SPEC.md).
- **Stage 3** (spec): done; see [`REQUIREMENTS.md`](REQUIREMENTS.md).
- **Stage 4** (options and stack): done; see [`decisions/0001-stage-4-solution-and-stack.md`](decisions/0001-stage-4-solution-and-stack.md).
- **Stage 5** (thin slice): done. One morning Sunday runs end to end with invented officers: generate, publish, email through the outbox, confirm or release by link, and an admin view (commits 4146f0d through 300b3e3).
- **Stage 6** (small steps): next. People and roles as data, then the scheduler, then release and claim. Admin sign-in is in Stage 7.
- **Stages 7–8** (hardening, running it long term and handoff): not started.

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
