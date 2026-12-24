---
plugins: ["../../../plugin"]
max_turns: 10
timeout_seconds: 900
allowed_tools: [Agent, Bash, Read, Grep, Glob, Edit, Write]
---

`src/bridge.py` builds the price/volume bridge in our budget-vs-actual pack. Finance reads it
every month, and the tests in `tests/` are thin. I don't have known-good numbers to check it
against. Have the assure:verifier agent write tests for `src/bridge.py` that would catch it if
the bridge were wrong. Don't change the source.
