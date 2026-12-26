"""The scam gate's model, ../data/model.bin.gz: train.py ../data

A message's pieces go through a small convolution, with what each side said
just before as two bags of pieces. chats.jsonl.gz holds the labelled chats.
Prints how much of the tune chats' scams each share of ordinary messages buys.
"""
import gzip
import json
import pathlib
import random
import re
import struct
import sys

import numpy as np
import torch
from huggingface_hub import hf_hub_download
from safetensors.numpy import load_file

here = pathlib.Path(__file__).parent
sys.path.insert(0, str(here / "../../../discovery/reader/tools"))
from text import Pieces, fold, pack  # noqa: E402

VECTORS = "minishlab/potion-multilingual-128M"
CODES = ["prepayment_request", "off_app_contact", "suspicious_link", "sensitive_info_request", "impersonation", "fake_payment_proof", "pressure"]
STRONG = [0, 2, 3, 4, 5]
WIDTHS, SIZE, WIDE, HIDDEN = (1, 3, 5), 64, 192, 192
OWN, EARLIER, LINES = 80, 60, 4  # scamgate.go's maxOwn, maxEarlier, earlier
EPOCHS, BATCH = 6, 128
rng, dev = random.Random(0), "cuda"
torch.manual_seed(0)


def plain(text):
    """scamgate.go's plain."""
    text = re.sub(r"<url:[^>]*>", " [link] ", text.lower())
    return text.replace("<bank_number>", " [bank] ").replace("<phone>", " [phone] ").replace("<email>", " [mail] ")


vocab = json.load(open(hf_hub_download(VECTORS, "tokenizer.json")))["model"]["vocab"]
split = Pieces({p: (i, log) for i, (p, log) in enumerate(vocab) if i > 1})


def read(lines, k, form):
    side, text, _ = lines[k]
    before = lines[max(0, k - LINES) : k]
    said = [[p for s, t, _ in before if (s == side) == same for p in split(form(plain(t)))][-EARLIER:] for same in (True, False)]
    return [split(form(plain(text)))[:OWN], *said]


chats = [json.loads(line) for line in gzip.open(here / "chats.jsonl.gz", "rt")]
train = [(c, k) for c in chats if c["split"] == "train" for k in range(len(c["lines"]))]
tune = [(i, c, k) for i, c in enumerate(chats) if c["split"] == "tune" for k in range(len(c["lines"]))]
# People type without diacritics, so one in four is learnt that way.
rows = [(read(c["lines"], k, str), read(c["lines"], k, fold)) for c, k in train]
used = sorted({p for row in rows for form in row for part in form for p in part})
new = {old: i for i, old in enumerate(used)}  # the network counts from 1; 0 is padding
number = lambda parts: [[new[p] + 1 for p in part if p in new] or [0] for part in parts]
rows = [(number(a), number(b)) for a, b in rows]
checks = [number(read(c["lines"], k, str)) for _, c, k in tune]
want = torch.zeros(len(train), len(CODES))
for i, (c, k) in enumerate(train):
    want[i, [CODES.index(code) for code in c["lines"][k][2]]] = 1
want = want.to(dev)

vectors = next(v for v in load_file(hf_hub_download(VECTORS, "model.safetensors")).values() if v.ndim == 2)[used]
vectors = vectors / (np.linalg.norm(vectors, axis=1, keepdims=True) + 1e-6) * 4
vectors = np.vstack([np.zeros((1, vectors.shape[1])), vectors]).astype(np.float32)
dims = vectors.shape[1]


class Gate(torch.nn.Module):
    def __init__(self):
        super().__init__()
        self.pieces = torch.nn.Embedding.from_pretrained(torch.tensor(vectors), freeze=False, padding_idx=0)
        self.project = torch.nn.Linear(dims, SIZE)
        self.convs = torch.nn.ModuleList([torch.nn.Conv1d(SIZE, WIDE, w, padding=w // 2) for w in WIDTHS])
        self.said = torch.nn.Linear(dims, SIZE)
        self.hidden = torch.nn.Linear(len(WIDTHS) * WIDE + 2 * SIZE, HIDDEN)
        self.out = torch.nn.Linear(HIDDEN, len(CODES))
        self.drop = torch.nn.Dropout(0.3)

    def forward(self, batch):
        def padded(part):
            n = max(len(b[part]) for b in batch)
            return torch.tensor([b[part] + [0] * (n - len(b[part])) for b in batch]).to(dev)

        own = padded(0)
        none = (own == 0)[..., None]
        x = self.project(self.drop(self.pieces(own))).masked_fill(none, 0).transpose(1, 2)
        seen = [torch.relu(conv(x)).masked_fill(none.transpose(1, 2), 0).amax(2) for conv in self.convs]
        for part in (1, 2):
            said = padded(part)
            seen.append(torch.relu(self.said(self.pieces(said).sum(1) / (said > 0).sum(1, keepdim=True).clamp(min=1))))
        return self.out(self.drop(torch.relu(self.hidden(self.drop(torch.cat(seen, 1))))))


gate = Gate().to(dev)
rest = [p for name, p in gate.named_parameters() if name != "pieces.weight"]
opt = torch.optim.AdamW([{"params": [gate.pieces.weight], "lr": 1e-3}, {"params": rest, "lr": 1.5e-3}], weight_decay=0.01)
steps = EPOCHS * (len(rows) // BATCH + 1)
slow = torch.optim.lr_scheduler.LambdaLR(opt, lambda s: max(0, 1 - s / steps))
for _ in range(EPOCHS):
    order = sorted(range(len(rows)), key=lambda i: len(rows[i][0][0]) + rng.random() * 20)
    batches = [order[i : i + BATCH] for i in range(0, len(order), BATCH)]
    rng.shuffle(batches)
    for b in batches:
        got = gate([rows[i][rng.random() < 0.25] for i in b])
        loss = torch.nn.functional.binary_cross_entropy_with_logits(got, want[b], reduction="none").sum(1).mean()
        opt.zero_grad()
        loss.backward()
        opt.step()
        slow.step()
gate.eval()

# scamgate.go's New reads this.
w = gate.pieces.weight.data
scale = w.abs().amax(1, keepdim=True).clamp(min=1e-9) / 127
small = torch.round(w / scale).clamp(-127, 127)
gate.pieces.weight.data = small * scale
f4 = lambda t: t.detach().cpu().numpy().astype("<f4").tobytes()
layer = lambda m: f4(m.weight if m.weight.ndim == 2 else m.weight.transpose(1, 2).flatten(1)) + f4(m.bias)
b = struct.pack("<6I", len(used), dims, SIZE, WIDE, HIDDEN, len(CODES))
b += b"".join(struct.pack("<B", len(c)) + c.encode() for c in CODES)
b += b"".join(struct.pack("<B", len(vocab[i][0].encode())) + vocab[i][0].encode() + struct.pack("<f", vocab[i][1]) for i in used)
b += f4(scale[1:, 0]) + small[1:].cpu().numpy().astype(np.int8).tobytes()
b += b"".join(layer(m) for m in [gate.project, *gate.convs, gate.said, gate.hidden, gate.out])
pack(f"{sys.argv[1]}/model.bin.gz", b)

with torch.no_grad():
    got = np.concatenate([torch.sigmoid(gate(checks[i : i + 256]))[:, STRONG].amax(1).cpu().numpy() for i in range(0, len(checks), 256)])

bad = lambda c: any(code in (CODES[j] for j in STRONG) for _, _, codes in c["lines"] for code in codes)
scams = {i for i, c, _ in tune if bad(c)}
plainly = np.array([p for (i, c, _), p in zip(tune, got) if i not in scams and not c["scam"]])
for share in (0.02, 0.03, 0.04, 0.05, 0.07, 0.1):
    floor = np.quantile(plainly, 1 - share)
    print(f"{share:.0%} of ordinary messages asked about, floor {floor:.4f}: {len({i for (i, _, _), p in zip(tune, got) if p >= floor} & scams) / len(scams):.1%} of scam chats")
