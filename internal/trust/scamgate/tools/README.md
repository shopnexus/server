# The scam gate's model

`python train.py ../data` writes `data/model.bin.gz` from `chats.jsonl.gz` in
about 5 minutes on a small GPU, and prints how many scam chats each share of
ordinary messages buys. Needs `torch`, `safetensors`, `huggingface_hub` and
`numpy`. After it, set `scamgate.go`'s `Floor` and run
`go test ./internal/trust/scamgate`.

`chats.jsonl.gz` has one generated chat a line, with the codes each message
shows. No real person's chat is in it. `split` is `train`, `tune` (for the
floor, the rules and the prompt) or `test`. Other models, given another
brief, wrote `tune` and `test`; one model labelled all three without
knowing who wrote what.

## What it is worth

450 of the `test` chats, checked message by message as they would arrive
(2026-12-26, `claude-haiku-5-5` as the AI model):

| | AI reads every message | The gate and the rules choose |
| --- | --- | --- |
| Scam chats warned about, of 100 | 99 | 97 |
| Ordinary chats warned about, per 1,000 | 129 | 43 |
| Messages the AI model reads | 100% | 12% |

The second column also has the prompt's third version and rules that leave a
number the other member asked for to the AI model. On all 1,987 chats it warns
about 94% of the scams and 37 in 1,000 ordinary chats, 11 of them from the AI
model. The ordinary chats were written to talk about deposits, transfers and
scams far more than real ones do, so real rates should be lower; nobody has
measured them.

The gate cannot replace the AI model. To find as many scams alone it would
warn in about 150 of 1,000 ordinary chats. Transformers 50 times its size,
trained on the same chats, did no better.
