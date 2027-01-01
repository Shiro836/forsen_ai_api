# BAJ AI

Twitch channel-point AI character, TTS, singing, and multi-character dialogue backend with an OBS overlay and mod control panel.

- **Characters & Voices:** Solo AI replies (with viewer images and per-viewer memory), multi-character skits, plain TTS, singing (`{sing}`), and Universal TTS with inline voice/audio filters and soundbites.
- **Control Panel:** Live queue skip, image reveal/hide, per-streamer word lists and custom filter rules, character card editor with AI assistant.
- **Filtering:** Per-streamer regex lists, Unicode art filter, `espeak-ng` phonetic word-boundary check, local LLM echo filter, plus spoken-phoneme guards inside the TTS and singing engines.
- **OBS Overlay:** WebSocket browser source with word-timed captions, image gating, and skip keybind script.

---

## Models & Engines

| Service | Port | Engine | Model(s) | Notes |
|---|---:|---|---|---|
| **LLM + Vision + Filter** | `:3334` | [`ggml-org/llama.cpp`](https://github.com/ggml-org/llama.cpp) (`llama-server`) | [`Shiro836/Qwen3.6-27B-BAJ-AI-RP-GGUF`](https://huggingface.co/Shiro836/Qwen3.6-27B-BAJ-AI-RP-GGUF) (`Q6_K_GDN_PRO`)<br>Vision: [`HauhauCS/Qwen3.6-27B-Uncensored-HauhauCS-Aggressive`](https://huggingface.co/HauhauCS/Qwen3.6-27B-Uncensored-HauhauCS-Aggressive) (`mmproj-f16`)<br>Draft: [`z-lab/Qwen3.6-27B-DFlash`](https://huggingface.co/z-lab/Qwen3.6-27B-DFlash) (`Q4_K_M`) | Character RP, dialogue/planner/detector, `llmfilter`, memory router/distiller, card assist, emote vision. `ngram-simple,draft-dflash` speculative decoding, unified Q8 KV. |
| **Main TTS (39 langs)** | `:5113` | [`Shiro836/index-tts-cuda`](https://github.com/Shiro836/index-tts-cuda) | Base: [`IndexTeam/IndexTTS-2`](https://huggingface.co/IndexTeam/IndexTTS-2)<br>LoRA: [`Shiro836/IndexTTS-2-Multilingual-LoRA`](https://huggingface.co/Shiro836/IndexTTS-2-Multilingual-LoRA) | Pure C++/CUDA pipeline (INT8 GPT + `s2mel` + BigVGAN-v2 CUDA kernel), inline code-aligner timings, GlotLID, phoneme guard. |
| **Chat / `{old}` TTS** | `:4111` | [`Shiro836/StyleTTS2`](https://github.com/Shiro836/StyleTTS2) (`STYLE_CUDA=1`) | [`Shiro836/StyleTTS2-Forsen`](https://huggingface.co/Shiro836/StyleTTS2-Forsen) | Pure-CUDA BF16 + FP32-DSP engine with NumPy IPA guard. |
| **Singing (`{sing}`)** | `:5114` | [`Shiro836/singing`](https://github.com/Shiro836/singing) (`SINGING_CUDA=1`) | SoulX-Singer + [`Plachta/Seed-VC`](https://huggingface.co/Plachta/Seed-VC) | Pure-CUDA 2-stage swap + spoken-ARPAbet guard. |
| **Emote Embeddings** | `:7997` | [`infinity_emb`](https://github.com/michaelfeil/infinity) (CPU) | [`jinaai/jina-clip-v2`](https://huggingface.co/jinaai/jina-clip-v2) | 7TV emote moderation matching (1024-dim). |
| **Memory Embeddings** | `:7998` | `scripts/memory_embed_server.py` | [`Qwen/Qwen3-Embedding-0.6B`](https://huggingface.co/Qwen/Qwen3-Embedding-0.6B) | Per-viewer character memory lookup. |
| **Clanker Bot** | — | OpenAI-compatible API | `deepseek-v4-flash` | `cmd/clanker` only; everything else runs locally on `:3334`. |

---

## Setup

### GPU Split
- **GPU 0 (48 GB, RTX 4090):** `llama-server` target (`Q6_K_GDN_PRO`, ~23.5 GiB) + `DFlash-Q4_K_M` (~1.0 GiB) + 4-slot unified Q8 KV + `index-tts-cuda` (~5.1 GiB).
- **GPU 1 (16 GB, RTX 4060 Ti):** `mmproj-f16` + `StyleTTS2` + `singing` + `Qwen3-Embedding-0.6B` (~4.5 GiB total).
- **CPU:** `infinity-emote` (`jina-clip-v2`), `espeak-ng`, `ffmpeg`, Go binaries, DBs.

### LLM (`:3334`)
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

Sampler presets live in [`pkg/llm/sampler.go`](pkg/llm/sampler.go) and [`pkg/oai/client.go`](pkg/oai/client.go):
- **Character RP:** `T=0.85, top_k=0, top_p=0.95, min_p=0.05, repeat_penalty=1.0, presence_penalty=0.5, dry_multiplier=0.5, dry_base=1.75, dry_allowed_length=3, dry_penalty_last_n=1024`
- **Dialogue / Card Assist:** `T=0.80` (`0.70–0.80` for card assist), `top_k=40, top_p=0.95, min_p=0.05, repeat_penalty=1.0, presence_penalty=0.3, dry_multiplier=0.5, dry_base=1.75, dry_allowed_length=3, dry_penalty_last_n=1024`
- **Filter / Detector / Planner / Memory / Vision:** `T=0.0`, penalties off (`repeat_penalty=1.0, presence_penalty=0.0, frequency_penalty=0.0, dry_multiplier=0.0`), `enable_thinking: false`.

### Main TTS (`:5113`)
From [`Shiro836/index-tts-cuda`](https://github.com/Shiro836/index-tts-cuda) with `IndexTeam/IndexTTS-2` + `Shiro836/IndexTTS-2-Multilingual-LoRA` merged:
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

### Other ML Services
- **StyleTTS2 (`:4111`):** `STYLE_CUDA=1 STYLE_PHONEME_GUARD=1` from [`Shiro836/StyleTTS2`](https://github.com/Shiro836/StyleTTS2) on GPU 1.
- **Singing (`:5114`):** `SINGING_CUDA=1 SINGING_STAGE_SWAP=1 SINGING_PHONEME_GUARD=1` (`uvicorn server:app --port 5114`) from [`Shiro836/singing`](https://github.com/Shiro836/singing) on GPU 1.
- **Emote Embeddings (`:7997`):** `infinity_emb v2 --model-id jinaai/jina-clip-v2 --trust-remote-code --device cpu --engine torch --port 7997 --batch-size 32`.
- **Memory Embeddings (`:7998`):** `python scripts/memory_embed_server.py` (`Qwen/Qwen3-Embedding-0.6B`) on GPU 1.

### Infra & Go Binaries
```bash
docker compose up -d          # postgres, emote-postgres, clickhouse, prometheus, loki, grafana
./scripts/build_prod.sh       # builds prod, twitch-ingest, clanker, emote-service

./prod -cfg-path cfg/cfg.yaml
./twitch-ingest -cfg-path cfg/cfg.yaml
./emote-service -cfg-path cfg/cfg.yaml
./clanker -cfg-path cfg/cfg.yaml
```
Host deps: `ffmpeg`, `ffprobe`, `espeak-ng`, `/usr/share/cracklib/cracklib-small`, plus MinIO/S3 for images and voice refs.

---

## TODO
- [x] Control panel sharing and content filtering
- [x] Character images and vision
- [x] Fine-tuned Qwen3.6-27B (`Q6_K_GDN_PRO`) + per-task samplers
- [x] Full-CUDA `IndexTTS-2` + 39-language LoRA
- [x] Multi-character dialogue & singing (`{sing}`)
- [x] Move images and voice refs from Postgres to MinIO
- [x] Span-tree audio filters (`pkg/audiotree`)
- [x] Per-viewer character memory (`Qwen3-Embedding-0.6B`)
- [ ] TTS streaming for lower first-word latency
