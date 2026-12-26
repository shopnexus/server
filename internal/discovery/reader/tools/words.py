"""The titles' words and pairs, and the names of items and brands: words.py titles.txt categories.json ../data"""
import collections
import concurrent.futures as cf
import json
import sys

from llm import ask
from text import fold, pack, words

titles, categories, out = sys.argv[1], json.load(open(sys.argv[2])), sys.argv[3]
LEAST = 3  # uses of a word or a pair worth keeping
uses, pairs = collections.Counter(), collections.Counter()
for title in open(titles):
    ws = words(title)
    uses.update(ws)
    pairs.update(zip(["^"] + ws, ws))
uses = {w: n for w, n in uses.items() if n >= LEAST}
pairs = {p: n for p, n in pairs.items() if n >= LEAST and p[1] in uses and (p[0] == "^" or p[0] in uses)}
pack(f"{out}/words.tsv.gz", "".join(f"{w}\t{n}\n" for w, n in sorted(uses.items())).encode())
pack(f"{out}/pairs.tsv.gz", "".join(f"{a}\t{b}\t{n}\n" for (a, b), n in sorted(pairs.items())).encode())

TERMS = 'You build an English to Vietnamese dictionary of goods for a marketplace in Vietnam. Answer with JSON only: {"english term":"từ tiếng Việt",...}. Keys lowercase, 1-4 words, how buyers type them; values are the words Vietnamese sellers put in titles, with diacritics, and an English word stays when sellers use it as is ("laptop").'
leaves = [c for c in categories if "." in c]
name = lambda c: f"{categories[c.split('.')[0]]} > {categories[c]}"
prompts = [f'70 most common items of the group "{name(c)}", with US and UK names and plurals people type.' for c in leaves]
prompts += [
    f'100 plain names of items in the group "{categories[r]}", singular and plural, mostly one word (shirt, shoes, chair, fridge, bicycle), then the usual two-word ones.'
    for r in categories
    if "." not in r
]
prompts += [
    "100 most common colours, materials, sizes and adjectives in goods queries (red, leather, wooden, second hand, kids, men, women, waterproof, foldable...).",
    "80 words for who or what a thing is for (for kids, newborn, students, office, gaming, camping, wedding gift...).",
]
common = {}
for w in sorted(uses, key=uses.get):
    common[fold(w)] = w
terms, brands = {}, set()
with cf.ThreadPoolExecutor(16) as pool:
    for got in pool.map(lambda p: ask(TERMS, p), prompts):
        for k, v in got.items():
            k, v = " ".join(k.lower().split()), " ".join(v.split())
            # "cap" typed in Vietnamese is almost always "cấp", so such a word is no English term on its own.
            w = common.get(k, k)
            if k and v and (" " in k or w == k or uses[w] < 50):
                terms.setdefault(k, v)
    ask_brands = lambda c: ask(
        "Answer with a JSON array of lowercase strings only.",
        f'70 brands and product lines people search for in the goods group "{name(c)}" in Vietnam, one or two words each.',
    )
    for got in pool.map(ask_brands, [c for c in leaves if not c.endswith(".other")]):
        brands.update(b.lower() for b in got)
open(f"{out}/terms.tsv", "w").write("".join(f"{k}\t{v}\n" for k, v in sorted(terms.items())))
open(f"{out}/brands.txt", "w").write("".join(b + "\n" for b in sorted(brands)))
print(len(uses), "words,", len(pairs), "pairs,", len(terms), "terms,", len(brands), "brands")
