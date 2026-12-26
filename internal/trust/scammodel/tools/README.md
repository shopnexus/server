# The scam model

`python train.py ../data` writes `data/model.bin.gz` from `chats.jsonl.gz` in
about 5 minutes on a small GPU, and prints how many scam chats each share of
ordinary messages buys. Needs `torch`, `safetensors`, `huggingface_hub` and
`numpy`. After it, set `scammodel.go`'s `floors` on the `tune` chats and run
`go test ./internal/trust/scammodel`.

`chats.jsonl.gz` has one generated chat a line, with the codes each message
shows. No real person's chat is in it. `split` is `train`, `tune` (for the
floors and the rules) or `test`. Other models, given another brief, wrote
`tune` and `test`; one model labelled all three without knowing who wrote
what.

## What it is worth

The `test` chats, checked message by message as they would arrive
(2026-12-26). Until that day a language model, `claude-haiku-5-5`, read the
messages the rules and this model found suspicious; it was dropped for its
cost.

| | Rules alone | Rules and this model | With the language model |
| --- | --- | --- | --- |
| Scam chats warned about, of 100 | 40 | 69 | 94 |
| Ordinary chats warned about, per 1,000 | 27 | 45 | 37 |

Lower floors find more: about 80 of 100 scams, for 60 to 65 warnings per
1,000 ordinary chats. The ordinary chats were written to talk about deposits,
transfers and scams far more than real ones do, so real rates should be lower;
nobody has measured them.

Five models averaged, and transformers 50 times its size trained on the same
chats, did no better.
