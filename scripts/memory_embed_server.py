#!/usr/bin/env python3
"""Local HTTP embedding server for Qwen3-Embedding-0.6B on GPU 1."""

import argparse
import os
import threading
from typing import List, Optional, Union

import torch
import uvicorn
from fastapi import FastAPI, HTTPException
from pydantic import BaseModel
from sentence_transformers import SentenceTransformer

DEFAULT_MODEL = os.environ.get("MEMORY_EMBED_MODEL", "Qwen/Qwen3-Embedding-0.6B")


class EmbedRequest(BaseModel):
    input: Union[str, List[str]]
    prompt_name: Optional[str] = ""
    model: Optional[str] = None


def load_model(model_id: str) -> tuple[SentenceTransformer, str, int]:
    device = "cuda" if torch.cuda.is_available() else "cpu"
    model_kwargs = {}
    if device == "cuda":
        model_kwargs["torch_dtype"] = torch.bfloat16

    try:
        model = SentenceTransformer(
            model_id,
            device=device,
            model_kwargs=model_kwargs,
            trust_remote_code=True,
        )
    except TypeError:
        model = SentenceTransformer(model_id, device=device, trust_remote_code=True)
        if device == "cuda":
            model = model.to(dtype=torch.bfloat16)

    model.eval()
    with torch.inference_mode():
        warm = model.encode(["warmup"], normalize_embeddings=True, show_progress_bar=False)
    dim = int(warm.shape[1])
    return model, device, dim


def create_app(model_id: str) -> FastAPI:
    model, device, dim = load_model(model_id)
    infer_lock = threading.Lock()

    app = FastAPI(title="Memory Embedding Server")

    @app.get("/health")
    def health():
        return {
            "status": "ok",
            "model": model_id,
            "device": device,
            "dim": dim,
        }

    @app.post("/embeddings")
    def embeddings(req: EmbedRequest):
        texts = [req.input] if isinstance(req.input, str) else list(req.input)
        if not texts:
            return {"embeddings": [], "model": model_id, "dim": dim}

        prompt_name = (req.prompt_name or "").strip() or None
        try:
            with infer_lock, torch.inference_mode():
                kwargs = {
                    "normalize_embeddings": True,
                    "show_progress_bar": False,
                    "batch_size": 32,
                }
                if prompt_name:
                    kwargs["prompt_name"] = prompt_name
                vecs = model.encode(texts, **kwargs)
        except Exception as exc:
            raise HTTPException(status_code=500, detail=str(exc)) from exc

        return {
            "embeddings": vecs.tolist(),
            "model": model_id,
            "dim": dim,
        }

    return app


def main() -> None:
    parser = argparse.ArgumentParser(description="Run Qwen3-Embedding-0.6B HTTP server")
    parser.add_argument("--host", default="127.0.0.1")
    parser.add_argument("--port", type=int, default=7998)
    parser.add_argument("--model", default=DEFAULT_MODEL)
    args = parser.parse_args()

    app = create_app(args.model)
    uvicorn.run(app, host=args.host, port=args.port, log_level="info")


if __name__ == "__main__":
    main()
