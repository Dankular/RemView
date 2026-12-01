#pragma once

#include <array>
#include <cstdint>
#include <optional>
#include <span>
#include <vector>

namespace remview {
constexpr std::array<uint8_t, 4> lengthPrefix(uint32_t length) {
    return {static_cast<uint8_t>(length >> 24), static_cast<uint8_t>(length >> 16),
            static_cast<uint8_t>(length >> 8), static_cast<uint8_t>(length)};
}

class HevcStream {
public:
    // An empty prefix means the access unit is ready to send as-is.
    std::optional<std::span<const uint8_t>> prepare(std::span<const uint8_t> accessUnit);

private:
    std::array<std::vector<uint8_t>, 3> parameterSets_;
    std::vector<uint8_t> prefix_;
    bool started_ = false;
};
}
