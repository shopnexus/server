# The reader's data

`data/` is made here, by hand, when the categories or what people sell change
enough to matter. The Go side only reads it.

| File | From | Script |
| --- | --- | --- |
| `words.tsv.gz`, `pairs.tsv.gz` | listing titles | `words.py` |
| `terms.tsv`, `brands.txt` | a model, asked once per category | `words.py` |
| `model.bin.gz` | labelled queries and titles | `train.py` |

1. Export the active titles, one per line, to `titles.txt`, and the categories
   as `{"code": "name"}` to `categories.json`.
2. `python words.py titles.txt categories.json ../data` with `LLM_URL`,
   `LLM_KEY` and `LLM_MODEL` set (any OpenAI-compatible API).
3. New queries, one per line: `python label.py queries.txt categories.json >>`
   a copy of `labels.jsonl`, packed again into `labels.jsonl.gz`.
4. `python train.py titles.txt categories.json ../data` on a GPU, about 5
   minutes: a multilingual model learns the labels, then teaches the small one.
   Needs `torch`, `transformers`, `safetensors`, `huggingface_hub` and `numpy`.
5. `go test ./internal/discovery/reader`.

`labels.jsonl.gz` holds queries and titles a model labelled with the
categories a person would want to browse. Searches of real people are not in
it: the shipped model also saw 501 of those, without who made them.

## How the settings were chosen

About 800 queries, most written by a model, ran against a copy of 80,000
listings, and a model that did not see which search made a page graded each
listing from 0 to 3. nDCG@10 on the 190 of them kept out of every choice
(2026-12-26):

| Search | Signed in | Guest |
| --- | --- | --- |
| Words as typed | 0.737 | 0.678 |
| An LLM reading each query, as search did before | 0.690 | |
| This reader | 0.770 | 0.737 |

The LLM's reading with this reader's weights scored 0.841, so the reading
itself can still improve. After that run the dictionary grew and brand words
stopped keeping their diacritics off, worth 0.016 signed in and 0.011 for
guests on all 800.
