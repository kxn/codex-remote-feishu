#!/usr/bin/env python3
"""Synchronize internal/modelcard/modelcards.json from models.dev + local overrides.

By default fetches https://models.dev/api.json, filters to standard LLM cards with
context/output limits, merges internal/modelcard/overrides.json with highest
priority, and writes internal/modelcard/modelcards.json deterministically.
Pass --offline to rebuild strictly from overrides.json + existing modelcards.json.
"""

from __future__ import annotations

import argparse
import datetime as dt
import json
import pathlib
import sys
import urllib.request

REPO_ROOT = pathlib.Path(__file__).resolve().parents[2]
MODELCARD_DIR = REPO_ROOT / "internal" / "modelcard"
OVERRIDES_PATH = MODELCARD_DIR / "overrides.json"
OUTPUT_PATH = MODELCARD_DIR / "modelcards.json"
MODELS_DEV_URL = "https://models.dev/api.json"

ALLOWED_PROVIDER_PREFIXES = (
    "openai",
    "anthropic",
    "google",
    "deepseek",
    "xiaomi",
    "moonshotai",
    "zhipuai",
    "zai",
    "minimax",
    "alibaba",
    "qwen",
    "xai",
    "bytedance",
    "volcengine",
    "mistral",
    "meta",
)


def infer_reasoning_efforts(model_id: str, family: str, reasoning: bool) -> tuple[list[str], str]:
    if not reasoning:
        return [], ""
    low = model_id.lower()
    if low.startswith("gpt-5") or family == "OpenAI GPT":
        return ["low", "medium", "high", "xhigh"], "high"
    if low.startswith("claude-"):
        if "haiku" in low:
            return ["low", "medium", "high"], "medium"
        return ["low", "medium", "high", "max"], "high"
    if low.startswith("deepseek-"):
        return ["low", "high", "max"], "high"
    return ["low", "medium", "high"], "high"


def convert_models_dev(raw: dict) -> list[dict]:
    by_id: dict[str, dict] = {}
    for prov_id, prov in sorted(raw.items()):
        if not isinstance(prov, dict):
            continue
        prov_norm = str(prov_id).lower()
        if not any(prov_norm.startswith(p) for p in ALLOWED_PROVIDER_PREFIXES):
            continue
        prov_name = str(prov.get("name") or prov_id)
        models = prov.get("models")
        if not isinstance(models, dict):
            continue
        for model_key, info in sorted(models.items()):
            if not isinstance(info, dict):
                continue
            model_id = str(info.get("id") or model_key).strip().lower()
            if "/" in model_id:
                model_id = model_id.rsplit("/", 1)[-1]
            if not model_id:
                continue
            limit = info.get("limit") or {}
            ctx = int(limit.get("context") or 0)
            out = int(limit.get("output") or 0)
            if ctx < 4096 or out < 256:
                continue
            modalities = info.get("modalities") or {}
            inputs = [str(x).lower() for x in (modalities.get("input") or [])]
            vision = "image" in inputs
            reasoning = bool(info.get("reasoning"))
            family = str(info.get("family") or prov_name).strip()
            efforts, default_effort = infer_reasoning_efforts(model_id, family, reasoning)
            card = {
                "id": model_id,
                "displayName": str(info.get("name") or model_id).strip(),
                "family": family,
                "contextWindow": ctx,
                "maxOutputTokens": out,
                "vision": vision,
                "reasoning": reasoning,
            }
            if efforts:
                card["reasoningEfforts"] = efforts
            if default_effort:
                card["defaultReasoningEffort"] = default_effort
            if model_id.startswith(("gpt-5", "gpt-4", "o3", "o4")):
                card["supportsPriceGuard272K"] = True
            existing = by_id.get(model_id)
            if existing is None or ctx > existing.get("contextWindow", 0):
                by_id[model_id] = card
    return [by_id[k] for k in sorted(by_id)]


def merge_cards(base_cards: list[dict], override_cards: list[dict]) -> list[dict]:
    override_ids = {str(c.get("id", "")).strip().lower(): c for c in override_cards if c.get("id")}
    merged: list[dict] = list(override_cards)
    for card in base_cards:
        cid = str(card.get("id", "")).strip().lower()
        if not cid or cid in override_ids:
            continue
        merged.append(card)
    return merged


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--offline", action="store_true", help="Rebuild using existing local files only")
    parser.add_argument("--url", default=MODELS_DEV_URL, help="Remote models.dev API URL")
    args = parser.parse_args()

    overrides = json.loads(OVERRIDES_PATH.read_text(encoding="utf-8"))
    override_cards = overrides.get("cards", [])

    base_cards: list[dict] = []
    source = "overrides-only"
    updated_at = overrides.get("updatedAt") or dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")

    if not args.offline:
        req = urllib.request.Request(args.url, headers={"User-Agent": "codex-remote-modelcard-sync/1.0"})
        with urllib.request.urlopen(req, timeout=20) as resp:
            payload = json.loads(resp.read().decode("utf-8"))
        base_cards = convert_models_dev(payload)
        source = "models.dev+overrides"
        updated_at = dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    elif OUTPUT_PATH.exists():
        existing = json.loads(OUTPUT_PATH.read_text(encoding="utf-8"))
        # Strip prior override/family fallback cards so offline rebuilds stay clean
        # when overrides.json entries are renamed or adjusted.
        base_cards = [
            c
            for c in existing.get("cards", [])
            if not c.get("prefixes") and not c.get("aliases") and not str(c.get("id", "")).endswith("-family")
        ]
        source = existing.get("source") or "embedded"

    snap = {
        "schemaVersion": 1,
        "updatedAt": updated_at,
        "source": source,
        "cards": merge_cards(base_cards, override_cards),
    }
    OUTPUT_PATH.write_text(json.dumps(snap, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(f"wrote {len(snap['cards'])} model cards ({source}) -> {OUTPUT_PATH}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
