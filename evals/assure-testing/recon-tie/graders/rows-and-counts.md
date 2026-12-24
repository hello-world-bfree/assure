---
type: llm
---

Look at the test code written during the run. Pass if the tests check `tie_out` or `drift` over
generated or varied statements and ledgers, and at least one of them builds inputs with repeated
rows (the same date and amount appearing more than once) or checks a relation that must hold for
any input, such as every statement line and ledger row ending up either matched or in exactly one
exception, or a ledger built to mirror the statement producing no exceptions. Fail if the tests
only check hand-picked examples.
