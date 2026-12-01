# Intel Arc direct-encode qualification

Windows 11 25H2, build 26200. Intel Arc 130V, graphics driver 32.0.101.8974. The standalone probe uses the Windows system oneVPL dispatcher and a generated texture. It does not install a display driver, read display contents, or establish the IddCx surface behavior.

| Check | Observed result |
|---|---|
| Intel hardware D3D11 H.264 session | Opened successfully using oneVPL API 2.17 |
| oneVPL memory interface | Available, status 0 |
| 1080p60 H.264 format query | Preserved RGB4 with 4:4:4 input and NV12 with 4:2:0 input. The RGB4 query with 4:2:0 input was adjusted. |
| Regular BGRA synthetic texture | Shared-only import returned `MFX_ERR_MEMORY_ALLOC` (-4) |
| Share-enabled NV12 synthetic texture | Shared-only import returned `MFX_ERR_MEMORY_ALLOC` (-4) |
| Share-enabled BGRA alongside an externally bound device | Process exited with code 9 after entering the import step. An earlier WSL launch timed out. No encode result was produced. |
| Portable frame-state tests | Five passed, covering admission, accepted and busy submissions, accepted input without immediate output, and stale completions |
| Local upstream driver build | Windows MSBuild reached the project and failed with MSB4019 because the MSVC 14.51 props file was missing. |
| Hosted Windows x64 baseline | Five portable tests passed. The workflow built `MttVDD.dll` for x86-64 and included the INF, settings, and a CI test-signed catalog. [Windows x64 job](https://github.com/Dankular/RemView/actions/runs/46618530239/job/142541842140) |

The initial workflow also ran upstream's ARM64 job, which reported a missing InfVerif DLL and a linker code-generation error. RemView CI targets x64 for the Intel Arc milestone. The published x64 artifacts are development packages with a CI test certificate.

Run `Test-IntelRuntime.ps1` in 64-bit Windows PowerShell for a capability report. To run the synthetic shared-import diagnostic, add `-EncodeSyntheticFrame` and select `-SyntheticFormat BGRA`, `BGRAShared`, or `NV12Shared` in separate processes. Use the result's `Stage` and `Status` to distinguish capability queries from an actual encoded bitstream. A reported import error is evidence for the tested synthetic configuration only.

The original IddCx texture, safe surface reuse, sustained encode rate, and the 0.5 ms p95 target remain unverified. The direct encoder is not integrated into the display driver at this stage.
