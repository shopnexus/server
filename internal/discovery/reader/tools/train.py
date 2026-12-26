"""The category model, model.bin.gz: train.py titles.txt categories.json ../data

A multilingual model learns the labelled queries, labels the titles' first
words by the thousand, and a sum of piece vectors with one hidden layer
learns from it. The small one alone ships.
"""
import gzip
import json
import random
import struct
import sys
import pathlib

import numpy as np
import torch
from huggingface_hub import hf_hub_download
from safetensors.numpy import load_file
from transformers import AutoModel, AutoTokenizer

from text import Pieces, clean, fold, pack

TEACHER, VECTORS = "intfloat/multilingual-e5-small", "minishlab/potion-multilingual-128M"
HIDDEN = 384
titles, categories, out = sys.argv[1], json.load(open(sys.argv[2])), sys.argv[3]
labels = list(categories) + ["none"]
index = {c: i for i, c in enumerate(labels)}
rows = [json.loads(l) for l in gzip.open(pathlib.Path(__file__).with_name("labels.jsonl.gz"), "rt")]
rng, dev = random.Random(0), "cuda"
torch.manual_seed(0)


def target(y):
    """The labels' probabilities, what they leave going to none."""
    t = np.zeros(len(labels), np.float32)
    for c, p in y:
        if c in index:
            t[index[c]] += p
    t /= max(t.sum(), 1)
    t[-1] = 1 - t.sum()
    return t


# The teacher.
tokenizer = AutoTokenizer.from_pretrained(TEACHER)
teacher = AutoModel.from_pretrained(TEACHER, add_pooling_layer=False).float().to(dev)
teacher.embeddings.word_embeddings.weight.requires_grad = False
head = torch.nn.Linear(teacher.config.hidden_size, len(labels)).to(dev)


def teach(texts):
    e = tokenizer(["query: " + t for t in texts], padding=True, truncation=True, max_length=40, return_tensors="pt").to(dev)
    mask = e["attention_mask"][..., None]
    return head((teacher(**e).last_hidden_state * mask).sum(1) / mask.sum(1))


want = torch.tensor(np.stack([target(r["y"]) for r in rows])).to(dev)
weight = torch.tensor([r.get("w", 1.0) for r in rows]).to(dev)
epochs, size = 5, 64
steps = epochs * (len(rows) // size + 1)
params = [p for p in teacher.parameters() if p.requires_grad]
opt = torch.optim.AdamW([{"params": params, "lr": 6e-5}, {"params": head.parameters(), "lr": 3e-3}], weight_decay=0.01)
warm = torch.optim.lr_scheduler.LambdaLR(opt, lambda s: min((s + 1) / 100, max(0, (steps - s) / steps)))
teacher.train()
for _ in range(epochs):
    order = sorted(range(len(rows)), key=lambda i: len(rows[i]["q"]) + rng.random() * 12)
    batches = [order[i : i + size] for i in range(0, len(order), size)]
    rng.shuffle(batches)
    for b in batches:
        texts = [clean(rows[i]["q"]) for i in b]
        # People type without diacritics, so one in five is learnt that way.
        texts = [fold(t) if rng.random() < 0.2 else t for t in texts]
        loss = (-(want[b] * torch.log_softmax(teach(texts), 1)).sum(1) * weight[b]).mean()
        opt.zero_grad()
        loss.backward()
        torch.nn.utils.clip_grad_norm_(params, 1.0)
        opt.step()
        warm.step()
teacher.eval()

# What the small model learns from: the queries, and pieces of titles.
texts = {clean(r["q"]) for r in rows}
queries = texts | {fold(t) for t in texts}
texts = set(queries)
for title in open(titles):
    w = title.split()
    if not w:
        continue
    for _ in range(2):
        n = rng.choice([1, 2, 2, 3, 3, 4, 5, 8, 12])
        at = rng.randrange(max(1, min(3, len(w) - n + 1))) if rng.random() < 0.3 else 0
        texts.add(clean(" ".join(w[at : at + n])))
texts = sorted(texts)
with torch.no_grad():
    want = torch.cat([torch.softmax(teach(texts[i : i + 256]).float(), 1).cpu() for i in range(0, len(texts), 256)])
del teacher
torch.cuda.empty_cache()

# Only the pieces these texts use ship.
vocab = json.load(open(hf_hub_download(VECTORS, "tokenizer.json")))["model"]["vocab"]
split = Pieces({p: (i, log) for i, (p, log) in enumerate(vocab) if i > 1})
ids = [split(t) for t in texts]
used = sorted({i for row in ids for i in row})
new = {old: i for i, old in enumerate(used)}
ids = [[new[i] for i in row] for row in ids]
vectors = next(v for v in load_file(hf_hub_download(VECTORS, "model.safetensors")).values() if v.ndim == 2)
vectors = vectors[used].astype(np.float32)


class Student(torch.nn.Module):
    def __init__(self):
        super().__init__()
        self.pieces = torch.nn.EmbeddingBag.from_pretrained(torch.tensor(vectors), freeze=False, mode="sum")
        self.hidden = torch.nn.Linear(vectors.shape[1], HIDDEN)
        self.out = torch.nn.Linear(HIDDEN, len(labels))
        self.drop = torch.nn.Dropout(0.1)

    def forward(self, rows):
        flat = torch.tensor([i for row in rows for i in row]).to(dev)
        starts = torch.tensor(np.cumsum([0] + [len(row) for row in rows[:-1]])).to(dev)
        h = self.pieces(flat, starts)
        h = h / (h.norm(dim=1, keepdim=True) + 1e-6) * 16
        return self.out(self.drop(torch.relu(self.hidden(h))))


student = Student().to(dev)
layers = [*student.hidden.parameters(), *student.out.parameters()]
opt = torch.optim.Adam([{"params": [student.pieces.weight], "lr": 5e-4}, {"params": layers, "lr": 1e-3}])
kept = [i for i, row in enumerate(ids) if row]
chance = np.array([3.0 if texts[i] in queries else 1.0 for i in kept])
chance /= chance.sum()
pick = np.random.default_rng(0)
for _ in range(14):
    order = pick.choice(kept, len(kept), p=chance)
    for i in range(0, len(order), 512):
        b = order[i : i + 512]
        loss = -(want[b].to(dev) * torch.log_softmax(student([ids[j] for j in b]), 1)).sum(1).mean()
        opt.zero_grad()
        loss.backward()
        opt.step()
    for group in opt.param_groups:
        group["lr"] *= 0.82

# model.go's loadModel reads this.
w = student.pieces.weight.data
scale = w.abs().amax(1, keepdim=True) / 127
small = torch.round(w / scale).clamp(-127, 127)
student.pieces.weight.data = small * scale
student.eval()
f4 = lambda t: t.detach().cpu().numpy().astype("<f4").tobytes()
b = struct.pack("<4I", len(used), vectors.shape[1], HIDDEN, len(labels))
b += b"".join(struct.pack("<B", len(c.encode())) + c.encode() for c in labels)
b += b"".join(struct.pack("<B", len(vocab[i][0].encode())) + vocab[i][0].encode() + struct.pack("<f", vocab[i][1]) for i in used)
b += f4(scale[:, 0]) + small.cpu().numpy().astype(np.int8).tobytes()
b += f4(student.hidden.weight) + f4(student.hidden.bias) + f4(student.out.weight) + f4(student.out.bias)
pack(f"{out}/model.bin.gz", b)
with torch.no_grad():
    learnt = [i for i, r in enumerate(rows) if r["y"] and split(clean(r["q"]))]
    got = torch.cat([student([[new[p] for p in split(clean(rows[i]["q"])) if p in new] for i in learnt[a : a + 512]]).argmax(1).cpu() for a in range(0, len(learnt), 512)])
right = sum(labels[g] == max(rows[i]["y"], key=lambda y: y[1])[0] for i, g in zip(learnt, got))
print(f"{len(used)} pieces; names the first label of {right / len(learnt):.0%} of the queries it learnt")
