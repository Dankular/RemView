#pragma once

namespace remview {
// Reads length-prefixed HEVC 8-bit 4:4:4 access units from stdin, decodes them with NVDEC, and presents
// them in a window on the NVIDIA adapter. Throws on any failure. Returns when stdin reaches end of stream.
void runNvdecPlayer(bool sharpen);

// True when a hardware NVIDIA adapter is present.
bool nvidiaAdapterPresent();
}
