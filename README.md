<div align="center">

<img src="docs/assets/hero.svg" width="100%" alt="The Forge: language models, the Radiance engine and live speech-to-speech on your own AMD Strix Halo machine">

[![License](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](LICENSE)
![Go](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoColor=white)
![Platform](https://img.shields.io/badge/platform-Linux%20%2F%20AMD-red)
[![Buy Me A Coffee](https://img.shields.io/badge/Buy%20Me%20A%20Coffee-support-FFDD00?logo=buymeacoffee&logoColor=black)](https://buymeacoffee.com/jsaigou)

**[Watch it work](#watch-it-work)** · **[Radiance](#radiance)** · **[Speech-to-speech](#speech-to-speech)** · **[Everything else](#everything-else)** · **[How it works](#how-it-works)** · **[Install](#install)** · **[Docs](#documentation)**

</div>

You have a machine with a lot of memory and an AMD GPU that can reach all of it — a Ryzen AI Max+ 395 "Strix Halo" box, say — and you want several language models on it, used by the apps you already use.

Running one model is the easy part. Several do not fit in memory at once, so somebody has to decide which one is loaded, and when to move one out to make room for another. That decision is the actual job, and it is usually done by hand.

The Forge does that job. You choose models in a web page. It loads a model when a request asks for one, makes room when memory runs short, and serves everything through one OpenAI-compatible address. It also runs a second engine, Radiance, beside llama.cpp, and it can hold a spoken conversation out loud.

## Watch it work

<video controls width="100%" src="https://github.com/user-attachments/assets/98220225-fa0e-42e1-a9a1-87f14acef4c5"></video>

**[Download the tour](docs/assets/forge-v0.8-tour.mp4)** — 1:47, 7.8 MB, no audio.

| | |
|---|---|
| **0:00** | The console: dashboard, models, scheduling, voices, settings and Smith on one machine |
| **0:11** | Memory in use right now, what each request cost, and the history behind those numbers |
| **0:28** | Model catalog and Add Model: search Hugging Face, pick the file that fits your memory, run the checks before anything downloads · [Adding a model](docs/adding-a-model.md) |
| **0:56** | Voice Studio and talk-studio: the voices you made, then a model you can interrupt mid-sentence · [Speech-to-speech](docs/speech-to-speech.md) |
| **1:17** | Profiling configs side by side on your own hardware, and the scheduler deciding what to load · [Scheduler](docs/scheduler.md) |
| **1:31** | Smith, the built-in operator: a health check that explains a problem and proposes a fix you approve · [Pitfalls](docs/pitfalls.md) |

## Radiance

Run [Radiance](https://codeberg.org/StillDeadcode/radiance) models next to llama.cpp, in the same console and behind the same API.

Radiance runs `.rad` files, which can keep different parts of a model at different precisions. On Strix Halo the installer builds our
[unofficial fork](https://github.com/jsaigou/radiance-strix) of the engine and adds it to the catalog, and ready-made models are on Hugging Face:

| Model | File | Memory in use | Measured speed |
|---|---:|---|---|
| [Qwen3.8-Flash-Next](https://huggingface.co/jsaigou/Qwen3.8-Flash-Next-UD-Size-radiance) | 84 GiB | about 93 GiB | 91 tokens/s across 3 requests |
| [Qwen3.6-35B-A3B](https://huggingface.co/jsaigou/Qwen3.6-35B-A3B-W4W5-RTN-radiance) | 21 GiB | about 34 GiB | 64 tokens/s, one request (early test) |

<sub>Measured by us on one Ryzen AI Max+ 395 with 128 GB, with the settings on each model card. Needs ROCm 10.x and `amdgpu.cwsr_enable=1`.</sub>

**[Set up Radiance →](docs/radiance.md)**

## Speech-to-speech

Talk to a model that **listens and speaks at the same time**. Interrupt it, talk over it, or let it fill a pause. This is not speech-to-text
followed by a reply: audio goes in and audio comes out, one 133 ms frame at a time.

<img src="docs/assets/talk-studio.png" width="100%" alt="talk-studio: name the character, pick a language, voice and scene, then start a conversation">

- **talk-studio** is the page you talk in: set a character and a scene, pick a voice, and replay recorded conversations.
- **forge-duplex** carries the live audio session. Its engine protocol is not tied to one model.
- **[Haru-4B](https://huggingface.co/jsaigou/Haru-4B-bf16-radiance)** is the first model, running on Radiance. On our test machine each step takes
  68 to 78 ms (median), within the 133 ms available. We have listened to English and Japanese.

You can try the whole audio path on any computer, with no GPU, using a stand-in that echoes your voice:

```bash
git clone https://github.com/jsaigou/the-forge.git && cd the-forge/go
go run ./cmd/forge-duplex
# second terminal, same folder:
TALK_STUDIO_LISTEN=127.0.0.1:8092 TALK_STUDIO_DUPLEX_URL=http://127.0.0.1:8086 \
  go run ./cmd/talk-studio
# open http://localhost:8092 and wear headphones
```

> Speech-to-speech is early. `sudo ./install.sh --target=public --haru` builds the engine, downloads Haru-4B (9.8 GiB) and starts
> `forge-duplex`; you run talk-studio yourself. The guide covers both.

**[Set up speech-to-speech →](docs/speech-to-speech.md)**

## Everything else

| Feature | What you get |
|---|---|
| **Load on demand** | Four model slots share the memory. A request loads its model; idle models are unloaded when space is needed. |
| **One API** | An OpenAI-compatible router (`a0`) in front of your local models and cloud providers, with failover, usage and cost tracking. |
| **Add models** | Search Hugging Face, see which files fit your memory, check, download. llama.cpp is built for you with Vulkan, and with ROCm (needed above about 63 GB) where its development files are installed. |
| **Measure** | Profile llama.cpp models on your hardware and compare them side by side. |
| **Look after itself** | Smith, a built-in agent, runs health checks and proposes fixes you can approve. |
| **Text-to-speech** | The installer sets up preset voices. Voice cloning and voice design need engines you set up yourself. [Voice Studio](https://github.com/jsaigou/forge-voice-studio) is the app for making voices. |
| **Pictures** | Send images to vision models through the same API. |
| **Speech-to-text and embeddings** | Optional installer steps; both are served by the router. |
| **For agents** | One OpenAI-compatible endpoint that loads whatever model a request names. |
| **Two languages** | Web console and command line in English and Japanese. |

<p align="center">
  <img src="docs/assets/console-light-dark.png" width="100%" alt="The web console in both themes: model bays, live memory use and what each bay holds">
</p>

<table>
<tr>
<td width="50%"><img src="docs/assets/add-model-dark.png" width="100%" alt="Add Model open on a Hugging Face search, with file sizes checked against this machine's memory"><br><sub>Add a model: search Hugging Face, pick a file, run the checks.</sub></td>
<td width="50%"><img src="docs/assets/benchmarks-dark.png" width="100%" alt="Benchmarks and profiling: a table of configs with profile status and measurements"><br><sub>Measure: profile configs on your own hardware, and see which are out of date.</sub></td>
</tr>
<tr>
<td width="50%"><img src="docs/assets/smith-chat-dark.png" width="100%" alt="Smith answering a health question, with the checks it ran"><br><sub>Smith: ask about health, get an answer with the evidence behind it.</sub></td>
<td width="50%"><img src="docs/assets/actioncard-dark.png" width="100%" alt="Smith's suggestion queue: a proposed runbook step with risk badge and verify text"><br><sub>Proposed fixes: each with its risk, and what it will verify after.</sub></td>
</tr>
<tr>
<td width="50%"><img src="docs/assets/routing-dark.png" width="100%" alt="Model provider routing: provider nodes and model nodes, colored by live link health"><br><sub>One router: local models and cloud providers behind one address.</sub></td>
<td width="50%"><img src="docs/assets/engines-dark.png" width="100%" alt="Engines page: the always-on embedding, speech-to-text and text-to-speech services"><br><sub>Always-on services: embeddings, speech in, speech out.</sub></td>
</tr>
</table>

## How it works

Three things carry most of the design, in plain terms:

- **Memory is the budget, not disk.** Four slots share one pool, and a load only starts once a fit gate has checked the model's real footprint
  against the memory actually available. [Slots and the memory ceiling →](docs/how-it-works.md#memory-slots-and-the-gtt-ceiling)
- **One address, whatever is loaded.** Apps talk to the router, never to a port that may or may not be holding a model. Ask for a model that
  isn't loaded and it loads, holding your request. [The router →](docs/how-it-works.md#the-router-identity-not-address)
- **Two engines, checked after launch.** llama.cpp and Radiance each need different flags; what an engine reports back is compared with what was
  asked for before a config is trusted. [Engines →](docs/how-it-works.md#engines-and-what-each-one-needs)

Numbers we measured, and what they cost us in wall-clock time: [How it works](docs/how-it-works.md) ·
[Why The Forge, and when not to pick it](docs/why-the-forge.md)

## How it fits together

<img src="docs/assets/architecture.svg" width="100%" alt="Apps, the web console and your voice connect to The Forge, which runs llama.cpp, Radiance and speech engines on the GPU">

## Install

**You need** Linux with systemd, at least 64 GB of memory, and an AMD GPU. Tested on one Strix Halo machine; other setups may work with
llama.cpp but are untested. Install Git, Go 1.26+, and Node.js 22+ first; the installer names anything else that is missing.

```bash
git clone https://github.com/jsaigou/the-forge.git && cd the-forge
sudo ./install.sh --target=public --dry-run    # see what it would do
sudo ./install.sh --target=public
```

| Option | Adds or changes |
|---|---|
| `--speech=kokoro` | Text-to-speech with preset voices, and Voice Studio |
| `--haru` | Speech-to-speech with Haru-4B (see above) |
| `--stt` | Speech-to-text (Qwen3-ASR, on the processor) |
| `--embeddings` | An embeddings engine |
| `--comfyui` | ComfyUI for image and video generation. Installed, never started for you. |
| `--no-radiance` | Skips the Radiance engine |
| `--no-llama` | Skips building llama.cpp |

If ROCm is not in a standard place, add it in front: `sudo ROCM_ROOT=/path/to/rocm ./install.sh --target=public`.

Then open the web console at <http://localhost:5000> to create your account, add a model, and make an API key. Point any OpenAI-compatible app at
`http://localhost:8085/v1`.

```bash
forge status                   # slots and memory
forge models                   # what you can load
forge load <name>              # load a model
forge tui                      # full-screen terminal console
```

## Documentation

| Guide | |
|---|---|
| [Why The Forge](docs/why-the-forge.md) | what it does that other tools leave to you, and when not to pick it |
| [How it works](docs/how-it-works.md) | memory, slots, the router, engines, and measured numbers |
| [Radiance](docs/radiance.md) | engine, models and settings |
| [Speech-to-speech](docs/speech-to-speech.md) | talk to a full-duplex model |
| [Adding a model](docs/adding-a-model.md) | from Hugging Face to a working config |
| [Router](docs/llm-router.md) | the API, providers and failover |
| [Scheduler](docs/scheduler.md) | slots, memory and reservations |
| [Deployment](docs/deployment.md) | services and operations |
| [Pitfalls](docs/pitfalls.md) | hardware problems worth knowing about |
| [Design records](docs/adr/) | why it works the way it does |

## Status

An early release, built and tested on one machine. Expect changes. No binaries or model weights are included: the installer builds from source,
and you download the models you choose.

## Support

If this saved you some GPU-memory headaches, [buymeacoffee.com/jsaigou](https://buymeacoffee.com/jsaigou).

## License

Apache-2.0, see [LICENSE](LICENSE). Radiance is by Deadcode (Apache-2.0). Models have their own licences.
