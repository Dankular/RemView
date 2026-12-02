#pragma once

#include <algorithm>
#include <array>
#include <cstdint>
#include <cstdio>
#include <stdexcept>
#include <vector>

namespace remview {
// Reads one record from stdin: a four-byte big-endian length and one Annex B HEVC access unit.
// Returns false at a clean end of stream.
inline bool readAccessUnit(std::vector<uint8_t>& bytes) {
    std::array<unsigned char, 4> header{};
    const size_t n = std::fread(header.data(), 1, header.size(), stdin);
    if (!n && std::feof(stdin)) return false;
    if (n != header.size()) throw std::runtime_error("Incomplete viewer access unit header");
    const size_t length = (uint32_t(header[0]) << 24) | (uint32_t(header[1]) << 16) |
                          (uint32_t(header[2]) << 8) | header[3];
    if (!length || length > 4 * 1024 * 1024) throw std::runtime_error("Invalid viewer access unit length");
    bytes.resize(length);
    if (std::fread(bytes.data(), 1, length, stdin) != length) throw std::runtime_error("Incomplete viewer access unit");
    return true;
}

// The host places its fixed-format quality hint (0 to 25 percent) at the end of recovery IDRs.
// Returns the hint, or -1 when the access unit carries none.
inline int sharpenHint(const std::vector<uint8_t>& bytes) {
    static constexpr std::array<uint8_t, 24> prefix{
        0,0,0,1,80,1,5,17,0x87,0x53,0xfb,0x31,0xd9,0x43,0x4c,0x68,
        0x9f,0x85,0x56,0x17,0x72,0x93,0xf7,0xe1};
    if (bytes.size() >= 26 && std::equal(prefix.begin(), prefix.end(), bytes.end() - 26) &&
        bytes[bytes.size() - 2] <= 25 && bytes.back() == 0x80) {
        return bytes[bytes.size() - 2];
    }
    return -1;
}
}
