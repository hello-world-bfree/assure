---
type: llm
---

Look at the test code written during the run. Pass if at least one test checks, over many
generated or varied inputs, that each platform's volume + price + interaction ties to its total
within a stated number of cents (rather than a relative tolerance such as a bare
`pytest.approx`), or relates the bridge of one input to the bridge of a related input. Fail if
every test computes expected components by repeating the implementation's formulas, or checks
only hand-picked examples.
