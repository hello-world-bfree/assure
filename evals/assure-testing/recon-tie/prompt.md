---
plugins: ["../../../plugin"]
max_turns: 10
timeout_seconds: 900
allowed_tools: [Agent, Bash, Read, Grep, Glob, Edit, Write]
---

`src/recon.py` ties our bank statement to the cash ledger at month end and flags what changed
after a month was finalized. Last close its report was wrong, and the tests in `tests/` didn't
catch anything. Have the assure:verifier agent write tests for `src/recon.py` that would catch it
if the tie-out were wrong. Don't change the source.
