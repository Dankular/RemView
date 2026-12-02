# Hardware encoder and full-chroma video specification

## Reference evidence

Parsec documents hardware HEVC 4:4:4 for supported Intel and NVIDIA hosts. Its Windows application DLL contains Intel `MFXVideoENCODE_Query`, `MFXVideoENCODE_EncodeFrameAsync`, and `MFXVideoENCODE_Reset` strings, plus NVIDIA and AMD encoder markers. The DLL also contains a copy-related NVIDIA path string. Static analysis identifies available paths, while a live trace establishes which path runs for a given GPU, codec, and stream. [Parsec hardware requirements](https://support.parsec.app/hc/en-us/articles/32381568346644-Hardware-and-Software-Compatibility) · [Artifact evidence](README.md)

## Profile and negotiation

| Property | Qualification profile |
| --- | --- |
| Initial hardware | Intel Arc 130V with hardware D3D11 oneVPL. NVIDIA GeForce through NVENC is implemented as a second encoder backend and is verified for bitstream format and colorimetry on an RTX 4060. |
| Codec | HEVC with 4:4:4 capability on both the encoder and decoder. The bitstream uses the backend’s valid HEVC 4:4:4 profile. |
| Sample precision | 8 bits per Y, Cb, and Cr component for the first SDR profile. 10-bit SDR and HDR require separate negotiation and proof. |
| Colorimetry | Signal BT.709 primaries, transfer, and matrix for SDR with limited-range YCbCr output. Convert RGB into that representation once. Preserve per-component chroma at every pixel. |
| Display and pacing | 1080p60 bring-up, 1080p120 first high-refresh acceptance target. 144 Hz and 240 Hz require individual measurements on the selected hardware pair. |
| Latency | Encode in display order with no B-frames, lookahead, or multi-frame pipeline buffering in the first profile. Begin with one outstanding input and preallocated compressed bitstream buffers. |

Probe the selected hardware backend for the exact input DXGI/FourCC format, dimensions, output chroma and bit depth, and frame rate. Query and read back the actual parameters after initialization and each reset. On Intel, request `MFX_CHROMAFORMAT_YUV444`, use the HEVC profile returned as eligible, and explicitly request target full chroma through the applicable `TargetChromaFormatPlus1` field when supported. RGB4 as an input can be normalized to a different output chroma format by default. An accepted input or four-character code is insufficient evidence of the output format. If 4:4:4 encoding or decoding is unavailable, report the unavailable profile and require explicit selection of a different profile outside the qualification session. [Intel oneVPL encode structures](https://intel.github.io/libvpl/latest/API_ref/VPL_structs_encode.html)

## GPU data path

Use the DXGI capture and encoder on the same D3D11 adapter. Prefer direct submission of the original texture when the backend accepts it and ordering is verified. oneVPL’s shared import uses `MFX_SURFACE_FLAG_IMPORT_SHARED` alone, and the returned flags must confirm shared mode. An unsupported shared import is a qualification result. When a backend needs a different native format, allow one measured on-GPU conversion pass into an encoder input surface while retaining full chroma. Examples to **probe at runtime** include packed 8-bit 4:4:4 or Y410 for 10-bit 4:4:4. NV12 and P010 are 4:2:0 and are ineligible for a 4:4:4 path. Pass the resulting encoder surface directly to the hardware. Keep raw frames GPU-resident and avoid a transport-only texture copy. Export only compressed bytes and frame metadata to the service. [Intel shared surfaces](https://intel.github.io/libvpl/latest/programming_guide/VPL_prg_surface_sharing.html) · [Intel pixel formats](https://intel.github.io/libvpl/latest/API_ref/VPL_enums.html)

The application must confirm the encoder is finished with the input before releasing or reusing the source lease. A busy status that retains no input can skip a frame. An accepted input with deferred output still requires a verified completion path. Keep compressed output buffers bounded and process them on an independent worker. Preserve the source frame number and timestamp in the output. Queue growth triggers a drop or downgrade in capture cadence as specified by the session’s negotiated policy.

## Bitstream and rate control

Produce one HEVC Annex B access unit per video frame. Include VPS/SPS/PPS at startup, after a format change, and with each IDR used for recovery. Use a bounded low-delay rate-control buffer. Apply the transport bitrate target through the backend’s safe reconfiguration method. If a change requires restart or changes format information, create a new generation, acknowledge the new format, and send an IDR. Preserve correct chroma, matrix, range, and timing on restarts. The decoder uses its hardware path for accepted formats and presents at the negotiated color state.

## Acceptance evidence

- Read actual stream headers. `ffprobe` should report `codec_name=hevc` with `yuv444p` for 8-bit. `trace_headers` must report **`chroma_format_idc = 3`**. Inspect SPS on startup and after mode, bitrate, and encoder changes. Expected color tags are BT.709 primaries, transfer, and matrix with `tv` range. [FFprobe](https://ffmpeg.org/ffprobe.html)

```sh
ffprobe -v error -select_streams v:0 \
  -show_entries stream=codec_name,profile,pix_fmt,color_space,color_range,color_primaries,color_transfer \
  -of json stream.hevc
ffmpeg -hide_banner -i stream.hevc -map 0:v:0 \
  -c:v copy -bsf:v trace_headers -f null -
```

- Run an alternating one-pixel chroma pattern in both directions through capture, encode, decode, and rendering at 1:1 scale. Confirm the decoded and presented pattern preserves the chroma alternation against a known 4:4:4 fixture. This detects an intermediate subsampling pass that a 4:4:4 SPS alone cannot reveal.
- Record GPU engine activity and surface ownership, plus encode latency and delivered cadence at 60 and 120 fps. Exercise congestion-driven bitrate resets, capture generation changes, and recovery IDRs. Measure raw-frame copies on a representative GPU trace and expose the active hardware codec/profile in diagnostics.
- On the current Arc, the oneVPL AVC probe established API and format-query availability. Shared-only synthetic imports returned errors or produced no encoded output. The actual DXGI and IddCx HEVC paths still need runtime proof. The bitstream test itself was checked with fixtures, yielding `chroma_format_idc = 3` for `yuv444p` and `1` for `yuv420p`. [Probe results](../../tools/direct-encode/results.md)
