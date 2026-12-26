"""Labels queries with the categories a person would want to browse: label.py queries.txt categories.json > labels.jsonl"""
import concurrent.futures as cf
import json
import sys

from llm import ask

queries = [q.strip() for q in open(sys.argv[1]) if q.strip()]
categories = json.load(open(sys.argv[2]))
SYSTEM = """You label search queries typed on a Vietnamese marketplace of new and used goods, in any language. For each query say which categories the person most likely wants to browse, as probabilities.
Rules: at most 4 categories; probabilities sum to at most 1. A clear query gets one category near 1. A vague one spreads. A root code (no dot) only when any of its subcategories fits equally. The main item is not its accessory: "iphone 12" is phones.iphone, "ốp iphone 12" is phones.accessories, "laptop" is the laptops themselves and not parts. An empty list when the words say nothing about a category.
Answer with JSON only: {"0":[["code",0.9]],"1":[]...}, one key for each query number.
Categories:
""" + "\n".join(f"{code} — {name}" for code, name in categories.items())


def label(batch):
    got = ask(SYSTEM, "\n".join(f"{i}: {q}" for i, q in enumerate(batch)), lambda d: len(d) == len(batch))
    return [{"q": q, "y": [[c, float(p)] for c, p in got[str(i)] if c in categories]} for i, q in enumerate(batch)]


with cf.ThreadPoolExecutor(16) as pool:
    for rows in pool.map(label, [queries[i : i + 40] for i in range(0, len(queries), 40)]):
        for row in rows:
            print(json.dumps(row, ensure_ascii=False))
