#include "wire.h"

#include <cstdlib>
#include <iostream>
#include <vector>

namespace {
void expect(bool condition, const char* message) {
    if (!condition) {
        std::cerr << message << '\n';
        std::exit(1);
    }
}

std::vector<uint8_t> sps(unsigned chroma, unsigned bitDepthMinus8) {
    std::vector<uint8_t> bits(104, 0);
    bits[7] = 1; // Single temporal layer, with temporal nesting.
    auto ue = [&](unsigned value) {
        const unsigned code = value + 1;
        unsigned width = 0;
        for (unsigned remainder = code; remainder; remainder >>= 1) ++width;
        bits.insert(bits.end(), width - 1, 0);
        for (unsigned position = width; position; --position) bits.push_back((code >> (position - 1)) & 1);
    };
    ue(0); // SPS ID.
    ue(chroma);
    if (chroma == 3) bits.push_back(0); // Interleaved color planes.
    ue(1920);
    ue(1080);
    bits.push_back(0); // No conformance window.
    ue(bitDepthMinus8);
    ue(bitDepthMinus8);
    bits.push_back(1);
    while (bits.size() % 8) bits.push_back(0);
    std::vector<uint8_t> nal{0, 0, 0, 1, 66, 1};
    unsigned zeros = 0;
    for (size_t index = 0; index < bits.size(); index += 8) {
        uint8_t byte = 0;
        for (size_t bit = 0; bit < 8; ++bit) byte = static_cast<uint8_t>((byte << 1) | bits[index + bit]);
        if (zeros == 2 && byte <= 3) { nal.push_back(3); zeros = 0; }
        nal.push_back(byte);
        zeros = byte == 0 ? zeros + 1 : 0;
    }
    return nal;
}

std::vector<uint8_t> accessUnit(bool idr, bool headers, unsigned chroma = 3, unsigned bitDepthMinus8 = 0) {
    std::vector<uint8_t> bytes;
    auto appendNal = [&](uint8_t type) {
        bytes.insert(bytes.end(), {0, 0, 0, 1, static_cast<uint8_t>(type << 1), 1, 0x80});
    };
    if (headers) {
        appendNal(32);
        const auto sequence = sps(chroma, bitDepthMinus8);
        bytes.insert(bytes.end(), sequence.begin(), sequence.end());
        appendNal(34);
    }
    appendNal(idr ? 19 : 1);
    return bytes;
}
}

int main() {
    expect(remview::lengthPrefix(0x01020304) == std::array<uint8_t, 4>{1, 2, 3, 4},
           "length prefix must be big-endian");
    remview::HevcStream stream;
    const auto start = accessUnit(true, true);
    const auto idr = accessUnit(true, false);
    const auto delta = accessUnit(false, false);
    expect(!stream.prepare(delta).has_value(), "first access unit must be an independently decodable IDR");
    expect(!stream.prepare(idr).has_value(), "first IDR must advertise VPS, SPS and PPS");
    expect(!stream.prepare(accessUnit(true, true, 1)).has_value(), "4:2:0 output must fail qualification");
    expect(!stream.prepare(accessUnit(true, true, 3, 2)).has_value(), "10-bit output must fail the 8-bit profile");
    expect(stream.prepare(start).value().empty(), "an IDR already carrying its headers needs no prefix");
    const auto repeatedHeaders = stream.prepare(idr);
    expect(repeatedHeaders && repeatedHeaders->size() == start.size() - idr.size(),
           "recovery IDR must receive the cached VPS, SPS and PPS");
    expect(stream.prepare(delta).value().empty(), "delta frames need no parameter-set prefix");
    const std::vector<uint8_t> invalid{0, 0, 0, 5, 2, 1, 0xff};
    expect(!stream.prepare(invalid).has_value(), "length-prefixed NALs are not Annex B");
    const std::vector<uint8_t> truncated{0, 0, 1, 2, 1};
    expect(!stream.prepare(truncated).has_value(), "a NAL header without payload is invalid");
}
