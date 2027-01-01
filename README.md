# BAJ AI

Twitch channel-point AI character, TTS, singing, and multi-character dialogue backend with an OBS browser-source overlay and moderator web control panel.

## Features
- **Custom AI Characters & Voices:** Viewers redeem channel-point rewards for solo AI character replies (with image/vision support and persistent viewer memory), multi-character agentic skits, plain TTS, singing (`{sing}`), and Universal TTS with inline voice/audio filters and soundbites.
- **Moderator Control Panel:** Live queue management (skip current/queued items, reveal/hide viewer images, per-streamer word lists and custom filter rules, character card builder with tool-calling AI assistant).
- **Multi-Layer Content Filtering:** Per-streamer regex word lists + deterministic Unicode art filter + `espeak-ng` phonetic word-boundary detector + local LLM verbatim-echo span filter, plus spoken-phoneme guards inside the TTS and singing engines.
- **OBS Overlay & Keybind:** WebSocket-driven browser source with word-timed karaoke captions, image gating, and skip keybind script.

---

## Models & Inference Engines

Every ML service runs locally over HTTP alongside the Go binaries:

| Component | Port | Inference Engine | Model(s) | Notes |
|---|---:|---|---|---|
| **Primary LLM + Vision + Filter LLM** | `:3334` | [`ggml-org/llama.cpp`](https://github.com/ggml-org/llama.cpp) (`llama-server`) | [`Shiro836/Qwen3.6-27B-BAJ-AI-RP-GGUF`](https://huggingface.co/Shiro836/Qwen3.6-27B-BAJ-AI-RP-GGUF) (`Q6_K_GDN_PRO`)<br>Vision: [`HauhauCS/Qwen3.6-27B-Uncensored-HauhauCS-Aggressive`](https://huggingface.co/HauhauCS/Qwen3.6-27B-Uncensored-HauhauCS-Aggressive) (`mmproj-f16`)<br>Draft: [`z-lab/Qwen3.6-27B-DFlash`](https://huggingface.co/z-lab/Qwen3.6-27B-DFlash) (`Q4_K_M`) | Serves character RP, agentic dialogue/planning/detection, `llmfilter`, memory routing/distillation, card assist, and emote vision. Uses `ngram-simple,draft-dflash` speculative decoding and unified Q8 KV cache. |
| **Main TTS (39 Languages)** | `:5113` | [`Shiro836/index-tts-cuda`](https://github.com/Shiro836/index-tts-cuda) (Full-CUDA C++ engine) | Base: [`IndexTeam/IndexTTS-2`](https://huggingface.co/IndexTeam/IndexTTS-2)<br>Multilingual LoRA: [`Shiro836/IndexTTS-2-Multilingual-LoRA`](https://huggingface.co/Shiro836/IndexTTS-2-Multilingual-LoRA) | Pure C++/CUDA 3-stage pipeline (INT8 GPT + compiled `s2mel` + BigVGAN-v2 CUDA kernel), inline code-aligner word timings, GlotLID language detection, and `PhoneEventSlurTCN` phoneme guard. |
| **Chat / `{old}` TTS** | `:4111` | [`Shiro836/StyleTTS2`](https://github.com/Shiro836/StyleTTS2) (`STYLE_CUDA=1` Pure-CUDA) | [`Shiro836/StyleTTS2-Forsen`](https://huggingface.co/Shiro836/StyleTTS2-Forsen) | Zero-PyTorch BF16 + FP32-DSP CUDA engine with NumPy spoken-IPA phoneme guard. |
| **Singing Synthesis (`{sing}`)** | `:5114` | [`Shiro836/singing`](https://github.com/Shiro836/singing) (`SINGING_CUDA=1` Pure-CUDA) | SoulX-Singer + [`Plachta/Seed-VC`](https://huggingface.co/Plachta/Seed-VC) (44.1 kHz F0 SVC) | 2-stage pinned H2D swap engine with spoken-ARPAbet phoneme guard. |
| **Emote Embeddings** | `:7997` | [`infinity_emb`](https://github.com/michaelfeil/infinity) (CPU) | [`jinaai/jina-clip-v2`](https://huggingface.co/jinaai/jina-clip-v2) | 1024-dim multimodal embeddings for 7TV emote moderation matching. |
| **Memory Embeddings** | `:7998` | `scripts/memory_embed_server.py` (`sentence-transformers`) | [`Qwen/Qwen3-Embedding-0.6B`](https://huggingface.co/Qwen/Qwen3-Embedding-0.6B) | Semantic retrieval for per-viewer character memories. |
| **Clanker Bot (Optional Cloud)** | — | OpenAI-compatible API | `deepseek-v4-flash` | Used by `cmd/clanker` only; all core stream/moderation flows stay local on `:3334`. |

---

## How We Run It

### Production GPU Split (2-GPU Layout)
- **GPU 0 (48 GB, e.g. RTX 4090):** `llama-server` target (`Q6_K_GDN_PRO`, `~23.5 GiB`) + `DFlash-Q4_K_M` (`~1.0 GiB`) + 4-slot unified Q8 KV cache + `index-tts-cuda` (`~5.1 GiB`).
- **GPU 1 (16 GB, e.g. RTX 4060 Ti):** `mmproj-f16` vision projector + `StyleTTS2` (`STYLE_CUDA=1`) + `singing` (`SINGING_CUDA=1`) + `Qwen3-Embedding-0.6B` (`~4.5 GiB` total).
- **CPU:** `infinity-emote` (`jina-clip-v2`), `espeak-ng`, `ffmpeg`, Go services, and databases.

### 1. Primary LLM (`llama-server` on `:3334`)
```bash
./llama-server \
  --model ./models/Qwen3.6-27B-BAJ-AI-RP-Q6_K_GDN_PRO.gguf \
  --mmproj ./models/mmproj-Qwen3.6-27B-Uncensored-HauhauCS-Aggressive-f16.gguf \
  --device CUDA0 \
  --mmproj-device CUDA1 \
  --n-gpu-layers 99 \
  --host 0.0.0.0 --port 3334 \
  --ctx-size 24576 --parallel 4 --kv-unified --cache-ram 49152 \
  -fa on -ctk q8_0 -ctv q8_0 \
  -md ./models/Qwen3.6-27B-DFlash-Q4_K_M.gguf \
  --spec-type ngram-simple,draft-dflash \
  --spec-ngram-simple-size-n 4 --spec-ngram-simple-size-m 24 \
  --spec-draft-n-max 4 --spec-draft-ngl 99 \
  --image-min-tokens 1024 --image-max-tokens 4096 \
  --jinja --reasoning off --no-reasoning-preserve \
  --alias qwen36-hauhau
```

Per-task sampling is configured directly in the Go clients ([`pkg/llm/sampler.go`](pkg/llm/sampler.go), [`pkg/oai/client.go`](pkg/oai/client.go)):
- **Solo Character RP:** `T=0.85, top_k=0, top_p=0.95, min_p=0.05, repeat_penalty=1.0, presence_penalty=0.5, dry_multiplier=0.5, dry_base=1.75, dry_allowed_length=3, dry_penalty_last_n=1024`
- **Multi-Character Dialogue / Card Assist:** `T=0.80` (`0.70–0.80` for card assist), `top_k=40, top_p=0.95, min_p=0.05, repeat_penalty=1.0, presence_penalty=0.3, dry_multiplier=0.5, dry_base=1.75, dry_allowed_length=3, dry_penalty_last_n=1024`
- **Filter / Detector / Planner / Memory / Vision:** `T=0.0` with all penalties explicitly disabled (`repeat_penalty=1.0, presence_penalty=0.0, frequency_penalty=0.0, dry_multiplier=0.0`) and `enable_thinking: false`.

### 2. Main TTS (`index-tts-cuda` on `:5113`)
Built from [`Shiro836/index-tts-cuda`](https://github.com/Shiro836/index-tts-cuda) with `IndexTeam/IndexTTS-2` + `Shiro836/IndexTTS-2-Multilingual-LoRA` merged:
```bash
FULL_CUDA=1 GPT_QUANT=int8 S2MEL_MODE=cfg S2MEL_STEPS=18 S2MEL_COMPILE=1 \
BIGVGAN_CUDA_KERNEL=1 CPU_OFFLOAD=1 CPU_TUCKER_CONFORMER=1 \
PHONEME_GUARD_DEVICE=cpu TEXT_FRONTEND_V2=1 MEL_WORKERS=4 \
python api_server_v2.py \
  --model_dir ./tts_models/lora_merged \
  --single_engine_lora --qwen_emo_mode disabled --ref_cache_size 128 \
  --code_aligner ./tts_models/code_aligner/run8.pt --code_aligner_threads 8 \
  --lid_model ./tts_models/glotlid/model.bin \
  --phoneme_guard ./tts_models/phoneme_guard/best.pt \
  --host 0.0.0.0 --port 5113
```

### 3. Chat TTS, Singing & Embeddings
- **StyleTTS2 (`:4111`):** `STYLE_CUDA=1 STYLE_PHONEME_GUARD=1` from [`Shiro836/StyleTTS2`](https://github.com/Shiro836/StyleTTS2) on GPU 1.
- **Singing (`:5114`):** `SINGING_CUDA=1 SINGING_STAGE_SWAP=1 SINGING_PHONEME_GUARD=1` (`uvicorn server:app --port 5114`) from [`Shiro836/singing`](https://github.com/Shiro836/singing) on GPU 1.
- **Emote Embeddings (`:7997`):** `infinity_emb v2 --model-id jinaai/jina-clip-v2 --trust-remote-code --device cpu --engine torch --port 7997 --batch-size 32`.
- **Memory Embeddings (`:7998`):** `python scripts/memory_embed_server.py` (`Qwen/Qwen3-Embedding-0.6B`) on GPU 1.

### 4. Infra & Go Services
1. Start Postgres (`pg_uuidv7`), pgvector (`emote-postgres`), ClickHouse (archive), and Prometheus/Loki/Grafana via Docker Compose (plus MinIO/S3 for images and voice references):
   ```bash
   docker compose up -d
   ```
2. Build all four static Go binaries (`prod`, `twitch-ingest`, `clanker`, `emote-service`):
   ```bash
   ./scripts/build_prod.sh
   ```
3. Run with a local `cfg/cfg.yaml` (gitignored):
   ```bash
   ./prod -cfg-path cfg/cfg.yaml
   ./twitch-ingest -cfg-path cfg/cfg.yaml
   ./emote-service -cfg-path cfg/cfg.yaml
   ./clanker -cfg-path cfg/cfg.yaml
   ```
   Host prerequisites for audio filters and phonetic moderation: `ffmpeg`, `ffprobe`, `espeak-ng`, and `/usr/share/cracklib/cracklib-small`.

---

## Roadmap
- [x] Control panel sharing and multi-layer content filtering
- [x] Character images and multimodal vision support
- [x] Fine-tuned Qwen3.6-27B roleplay model (`Q6_K_GDN_PRO`) + calibrated per-task samplers
- [x] Switched main TTS to Full-CUDA `IndexTTS-2` + 39-language multilingual LoRA
- [x] Multi-character agentic dialogue & singing synthesis (`{sing}`)
- [x] Move static media (images, voice references) from Postgres to MinIO/S3
- [x] Span-tree audio filter pipeline (`pkg/audiotree`)
- [x] Per-viewer semantic character memory (`Qwen3-Embedding-0.6B` + router/distiller)
- [ ] TTS streaming support to reduce first-word latency
