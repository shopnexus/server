"""One JSON answer from an OpenAI-compatible API named by LLM_URL, LLM_KEY and LLM_MODEL."""
import json
import os
import re
import urllib.request


def ask(system, user, good=bool, tries=4):
    body = {
        "model": os.environ["LLM_MODEL"],
        "max_tokens": 9000,
        "messages": [{"role": "system", "content": system}, {"role": "user", "content": user}],
    }
    headers = {"Content-Type": "application/json", "Authorization": "Bearer " + os.environ["LLM_KEY"]}
    last = None
    for _ in range(tries):
        try:
            request = urllib.request.Request(
                os.environ["LLM_URL"].rstrip("/") + "/chat/completions", json.dumps(body).encode(), headers
            )
            text = json.load(urllib.request.urlopen(request, timeout=180))["choices"][0]["message"]["content"]
            answer = json.loads(re.sub(r"^```(json)?|```$", "", text.strip(), flags=re.M))
            if good(answer):
                return answer
            last = "an incomplete answer"
        except (OSError, ValueError, KeyError) as err:
            last = err
    raise SystemExit(f"the model did not answer: {last}")
