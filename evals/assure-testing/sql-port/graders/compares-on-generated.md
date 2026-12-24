---
type: llm
---

Look at the test code written during the run. Pass if a test runs `department_totals` and
`department_totals_sql` on the same generated or varied inputs and compares the results, and the
comparison states how close the totals must be in currency terms (for example within a cent),
with a reason in a comment or name. Fail if the comparison uses exact float equality or a bare
`pytest.approx` with no stated reason, or if the tests only compare hand-picked examples.
