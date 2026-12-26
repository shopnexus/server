"""What Python and the Go reader must do alike to a text."""
import gzip
import re
import unicodedata

WORD = re.compile(r"[^\W_]+(?:[.\-/][^\W_]+)*")
MARK = re.compile(r"([!-/:-@\[-`{-~])")
AMOUNT = re.compile(
    r"(?:(?:dưới|duoi|trên|tren|từ|tu|đến|den|khoảng|khoang|tầm|tam|giá|under|below|over|above|around|max)\s*)*"
    r"\d+(?:[.,]\d+)?\s*(?:-|đến|den|to)?\s*\d*(?:[.,]\d+)?\s*(?:triệu|trieu|tr|củ|million|mil|vnd|đ|km|k|m)\b(?:\s*vnd)?",
    re.I,
)


def fold(s):
    s = unicodedata.normalize("NFD", s.lower()).replace("đ", "d")
    return "".join(c for c in s if not unicodedata.combining(c))


def words(s):
    return WORD.findall(unicodedata.normalize("NFC", s).lower())


def clean(q):
    """model.go's clean: the text the classifier reads."""
    return " ".join(AMOUNT.sub(" ", unicodedata.normalize("NFC", q)).lower().split()) or q.lower()


class Pieces:
    """model.go's split: the likeliest pieces of each word, vocab being {piece: (id, log probability)}."""

    def __init__(self, vocab):
        self.vocab, self.longest, self.seen = vocab, max(map(len, vocab)), {}

    def word(self, w):
        if w in self.seen:
            return self.seen[w]
        t = "▁" + w
        best = [(0.0, 0, -1)] + [None] * len(t)
        for i in range(len(t)):
            for j in range(i + 1, min(len(t), i + self.longest) + 1):
                p = self.vocab.get(t[i:j])
                if p is None and j > i + 1:
                    continue
                score, piece = (best[i][0] + p[1], p[0]) if p else (best[i][0] - 25, -1)
                if best[j] is None or score > best[j][0]:
                    best[j] = (score, i, piece)
        out, j = [], len(t)
        while j:
            _, i, piece = best[j]
            if piece >= 0:
                out.append(piece)
            j = i
        self.seen[w] = out
        return out

    def __call__(self, q):
        return [p for w in MARK.sub(r" \1 ", unicodedata.normalize("NFKC", q).lower()).split() for p in self.word(w)]


def pack(path, data):
    with open(path, "wb") as f, gzip.GzipFile(fileobj=f, mode="wb", mtime=0, compresslevel=9) as z:
        z.write(data)
