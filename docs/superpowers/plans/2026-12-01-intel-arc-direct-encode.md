# RemView Intel Arc Direct Encode Implementation Plan

> **For agentic workers:** Use the executing-plans or subagent-driven-development skill to implement the tasks in order. Check off steps after verifying their results.

**Goal** — Encode one virtual display at 1080p60 on the Intel Arc 130V from the original IddCx texture and measure the overhead.

**Architecture** — Fork VirtualDrivers at the approved revision. Keep the D3D11 device and frame acquisition in the upstream loop. Use Intel oneVPL shared surface import on that device and hand completed compressed frames to a local test consumer.

**Tech stack** — Windows 11 x64, matching Windows SDK and WDK, UMDF and IddCx, C++17 or later, D3D11, oneVPL API 2.10 or later with an Intel Xe hardware runtime, H.264 SDR, and Windows Performance Toolkit.

**Spec** — [Direct GPU game streaming](../specs/2026-12-01-direct-gpu-streaming-design.md)

## Global constraints

- Intel Arc 130V is the first backend. NVIDIA, HDR, networking, and gamepad integration are outside this milestone.
- Every accepted submission uses the original acquired texture on the same adapter. Require shared import and check the returned mode. A copy-only path fails qualification.
- Preserve the existing IddCx frame acquire and acknowledgement contract. Keep waits, detailed logging, and compressed output consumption outside active per-frame work. Check both overhead and achieved frame cadence.
- Test at 1080p60 SDR for ten minutes. Target at most **0.5 ms p95** for active per-frame work. Report GPU encode latency and consumer backpressure separately.

## Review focus

- Real desktop texture fails import, requests a format the H.264 encoder rejects, or comes from the wrong adapter. Task 2 checks each admission condition.
- Protected frame enters the capture loop. Task 2 checks that it is acknowledged without submission.
- Another frame arrives before the encoder has finished reading the current surface. Task 3 checks that another acquire is deferred until reuse is safe.
- Encoder reports busy or accepts input without immediately producing a bitstream. Task 3 tests each outcome and holds the input until its actual read is complete if accepted.
- The consumer stops reading or Windows replaces the swap-chain. Tasks 3 and 4 cover queue saturation, teardown, recovery, and stale completions.

## File map

| Files | Responsibility |
|---|---|
| `Virtual Display Driver (HDR)/MttVDD/Driver.cpp`, `Driver.h`, `MttVDD.vcxproj` | Upstream capture-loop integration, lifetime ownership, and Windows build wiring |
| `Virtual Display Driver (HDR)/MttVDD/DirectEncode.{h,cpp}` | oneVPL session, shared-only texture admission, submission, and completion |
| `Virtual Display Driver (HDR)/MttVDD/EncodeFrameState.h` | Small, testable state machine for one in-flight input and bounded compressed output |
| `tests/direct-encode/CMakeLists.txt`, `frame_state_tests.cpp` | Hardware-free state and admission tests |
| `tools/direct-encode/` | Deterministic test pattern, bitstream consumer, and performance report |

## Task 1 — Import and build the upstream baseline

- [ ] Bring the upstream history into an implementation branch. The local RemView repository already has `origin` configured. Use a separate local remote named `virtualdrivers` so source provenance stays visible and the existing destination is preserved.

```shell
git remote add virtualdrivers https://github.com/VirtualDrivers/Virtual-Display-Driver.git
git fetch --no-tags virtualdrivers d7244969b2aa8bb38e76d79505eda217996cefea
git merge --no-ff --allow-unrelated-histories d7244969b2aa8bb38e76d79505eda217996cefea
git submodule update --init --recursive
git merge-base --is-ancestor d7244969b2aa8bb38e76d79505eda217996cefea HEAD
```

- [ ] Use the current [supported SDK/WDK pairing](https://learn.microsoft.com/en-us/windows-hardware/drivers/other-wdk-downloads) or the matching EWDK. From its developer shell, build `msbuild "Virtual Display Driver (HDR)\MttVDD.sln" /m /p:Configuration=Release /p:Platform=x64`. Verify the DLL, INF, and build log. Preserve the upstream license and submodule revisions.
- [ ] In the designated Windows test environment, validate the baseline package, enumerate a virtual monitor at 1920×1080 and 60 Hz, and record the OS build, Intel driver version, adapter LUID, and supported refresh mode. Use [Microsoft’s driver test-signing workflow](https://learn.microsoft.com/en-us/windows-hardware/drivers/install/test-signing) for the fork. Run the upstream baseline before enabling direct encode.

## Task 2 — Qualify shared, same-device oneVPL import

**Interface** — `AdmissionResult EvaluateAdmission(const SurfaceFacts&) noexcept`. `SurfaceFacts` contains the four booleans below. `AdmissionResult` contains the five named results. Keep this function independent of Windows and oneVPL so the same test runs on Linux.

- [ ] Add admission tests with explicit failure messages. Pass `{adapterMatches=true, hardwareProtected=false, sharedImport=true, codecAcceptsFormat=true}` and require `Accepted`. Flip each field individually and require `WrongAdapter`, `Protected`, `CopyRequired`, or `UnsupportedFormat` respectively. Run the tests against the missing admission function first, then implement and rerun them.

```cpp
const SurfaceFacts direct{true, false, true, true};
Check(EvaluateAdmission(direct) == AdmissionResult::Accepted, "direct input");
const SurfaceFacts copyRequired{true, false, false, true};
Check(EvaluateAdmission(copyRequired) == AdmissionResult::CopyRequired, "copy rejected");
```
- [ ] Build the [oneVPL dispatcher](https://github.com/intel/libvpl/blob/main/INSTALL.md) for x64 and verify that it selects an Intel hardware implementation with D3D11 support. Bind the session to the swap-chain’s `ID3D11Device` with `MFXVideoCORE_SetHandle` and `MFX_HANDLE_D3D11_DEVICE`. Check the implementation and encoder settings at startup. Select low-delay AVC with async depth one and no B-frames. Obtain an `ID3D11Texture2D` from the acquired `IDXGIResource`. Use the real DXGI format and dimensions for the codec query.
- [ ] Wire the [oneVPL shared surface import](https://intel.github.io/libvpl/latest/programming_guide/VPL_prg_surface_sharing.html) with this parameter shape. Keep the returned surface alive for the required input lifetime. Check both the status and the returned flags before submitting.

```cpp
mfxSurfaceD3D11Tex2D source{};
auto& header = source.SurfaceInterface.Header;
header.SurfaceType = MFX_SURFACE_TYPE_D3D11_TEX2D;
header.SurfaceFlags = MFX_SURFACE_FLAG_IMPORT_SHARED;
header.StructSize = sizeof(source);
source.texture2D = acquiredTexture;
mfxFrameSurface1* imported = nullptr;
const mfxStatus status = memory->ImportFrameSurface(
    memory, MFX_SURFACE_COMPONENT_ENCODE, &header, &imported);
```

- [ ] Run the import on actual IddCx frames, record the texture format, LUID, reported import mode, and H.264 format check. Skip protected frames before they reach the backend. Stop this milestone with the exact check that failed if the hardware implementation cannot accept the original texture. Publish that result before considering a different capture or pixel-format path.
- [ ] Rerun the portable tests with `cmake -S tests/direct-encode -B out/direct-encode-tests`, `cmake --build out/direct-encode-tests --config Release`, and `ctest --test-dir out/direct-encode-tests -C Release --output-on-failure`. Commit the admission and build wiring together.

## Task 3 — Implement frame lifetime and bounded output

**Interface** — `FrameState::CanAcquire() const noexcept`, `FrameState::OnSubmit(SubmitResult) noexcept`, and `FrameState::OnInputReadComplete(uint64_t generation) noexcept`. The owner increments the generation on replacement. `SubmitResult` distinguishes `Busy`, `Accepted`, and `AcceptedWithoutOutput`. Output reservation and consumer operations use the same fixed-capacity queue.

- [ ] Write failing state tests for these sequences. An accepted submission blocks another acquire until its read completes. A busy submission with no input retained permits the next acquire. An accepted input without immediate output still holds the surface until its read is safe. A full bitstream queue skips new submissions, continues acknowledgements, and retains bounded memory. A completion from an older swap-chain generation cannot release or publish through the current generation.

```cpp
FrameState state{7};
state.OnSubmit(SubmitResult::AcceptedWithoutOutput);
Check(!state.CanAcquire(), "accepted input is still in use");
state.OnInputReadComplete(6);
Check(!state.CanAcquire(), "stale completion is ignored");
state.OnInputReadComplete(7);
Check(state.CanAcquire(), "current input can be reused");
```
- [ ] Implement the state with a generation, one pending input token, fixed-capacity compressed output, and a completion event. Use `MFXVideoENCODE_EncodeFrameAsync` on the original imported surface. Treat [oneVPL return codes and input retention](https://intel.github.io/libvpl/latest/API_ref/VPL_func_vid_encode.html) separately from bitstream delivery. Acknowledge IddCx after safe submission bookkeeping. Gate the next acquire on proof of input-read completion, using an event-driven wait between iterations if needed. A COM reference by itself cannot reserve the underlying pixels.
- [ ] Collect completed bitstreams on a worker. Reserve output capacity before accepting input and ensure the consumer cannot delay encoder completion. Preallocate per-frame state and compressed buffers. Write performance samples to bounded storage and export them off the capture thread. When the swap-chain is unassigned, stop submissions, retire outstanding reads safely, and discard stale completions before reopening the new generation.
- [ ] Support an opt-in local compressed-video test consumer. Keep the default display-only path usable after an encode failure. Rerun the portable tests, rebuild Release x64, and verify start, stop, and rapid mode changes with an actual monitor before committing.

## Task 4 — Run the hardware acceptance test

- [ ] Add a deterministic 60 Hz pattern with a visible changing frame ID. Save decoded frame IDs and per-frame timing data. Use a bounded, nonblocking test sink that can simulate a reader stall. Keep any captured content to the test pattern.
- [ ] Run the ten-minute continuous-motion encode. Use `QueryPerformanceCounter` intervals around active acquire, submit, and acknowledge work, and record wait time separately. Report active elapsed p50/p95/p99, effective output fps, graphics-encode completion latency, skipped frames, and maximum queue depth. Use [GPUView](https://learn.microsoft.com/en-us/windows-hardware/drivers/display/using-gpuview) with a short representative trace to confirm engine activity, inspect copy activity, and corroborate scheduling and CPU time.
- [ ] Pause the sink, resume it, change resolution, and reassign the swap-chain. Require bounded queues, correct surface ownership, continued acknowledgements under sink backpressure, and valid decoded frames after recovery. Compare the timings against the baseline on the same machine. Record the trace, commands, and pass/fail evidence in `tools/direct-encode/results.md`.
- [ ] Complete the milestone only after original-texture import, safe reuse, sustained cadence, and the overhead target are verified on the Arc host. Leave the UDP transport and UdeCx controller work in the parent design for their own implementation plans.
