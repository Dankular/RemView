#include "wire.h"

#include <algorithm>

namespace remview {
namespace {
struct StartCode {
    size_t offset;
    size_t bytes;
};

StartCode findStartCode(std::span<const uint8_t> data, size_t offset) {
    for (; offset + 2 < data.size(); ++offset) {
        if (data[offset] == 0 && data[offset + 1] == 0) {
            if (data[offset + 2] == 1) return {offset, 3};
            if (offset + 3 < data.size() && data[offset + 2] == 0 && data[offset + 3] == 1) {
                return {offset, 4};
            }
        }
    }
    return {data.size(), 0};
}

class SpsBits {
public:
    explicit SpsBits(std::span<const uint8_t> escaped) {
        bytes_.reserve(escaped.size());
        unsigned zeros = 0;
        for (uint8_t byte : escaped) {
            if (zeros == 2 && byte == 3) {
                zeros = 0;
                continue;
            }
            bytes_.push_back(byte);
            zeros = byte == 0 ? zeros + 1 : 0;
        }
    }
    unsigned read(unsigned count) {
        unsigned value = 0;
        if (count > 32 || !available(count)) return 0;
        for (unsigned i = 0; i < count; ++i, ++position_) {
            value = (value << 1) | ((bytes_[position_ / 8] >> (7 - position_ % 8)) & 1);
        }
        return value;
    }
    void skip(unsigned count) {
        if (available(count)) position_ += count;
    }
    unsigned ue() {
        unsigned leadingZeros = 0;
        while (valid_ && read(1) == 0) {
            if (++leadingZeros >= 32) valid_ = false;
        }
        if (!valid_) return 0;
        return ((1u << leadingZeros) - 1u) + read(leadingZeros);
    }
    bool valid() const { return valid_; }
private:
    bool available(unsigned count) {
        valid_ = valid_ && count <= bytes_.size() * 8 - position_;
        return valid_;
    }
    std::vector<uint8_t> bytes_;
    size_t position_ = 0;
    bool valid_ = true;
};

bool is8Bit444(std::span<const uint8_t> sps) {
    SpsBits bits(sps);
    bits.skip(4); // sps_video_parameter_set_id
    const unsigned sublayers = bits.read(3);
    if (sublayers > 6) return false;
    bits.skip(1 + 96); // Temporal nesting and general profile/tier/level.
    std::array<unsigned, 6> profileLevelFlags{};
    for (unsigned i = 0; i < sublayers; ++i) profileLevelFlags[i] = bits.read(2);
    if (sublayers) bits.skip((8 - sublayers) * 2);
    for (unsigned flags : profileLevelFlags) {
        if (flags & 2) bits.skip(88);
        if (flags & 1) bits.skip(8);
    }
    bits.ue(); // sps_seq_parameter_set_id
    if (bits.ue() != 3 || bits.read(1) != 0) return false;
    if (!bits.ue() || !bits.ue()) return false; // Coded dimensions.
    if (bits.read(1)) {
        for (unsigned i = 0; i < 4; ++i) bits.ue();
    }
    const auto lumaDepthMinus8 = bits.ue();
    const auto chromaDepthMinus8 = bits.ue();
    return bits.valid() && lumaDepthMinus8 == 0 && chromaDepthMinus8 == 0;
}
}

std::optional<std::span<const uint8_t>> HevcStream::prepare(std::span<const uint8_t> accessUnit) {
    std::array<std::span<const uint8_t>, 3> parameterSets;
    bool foundPicture = false;
    bool idr = false;
    auto current = findStartCode(accessUnit, 0);
    if (current.offset != 0) return std::nullopt;
    while (current.bytes != 0) {
        const size_t nal = current.offset + current.bytes;
        const auto next = findStartCode(accessUnit, nal);
        if (next.offset - nal < 3 || (accessUnit[nal] & 0x80) != 0 || (accessUnit[nal + 1] & 7) == 0) {
            return std::nullopt;
        }
        const unsigned type = (accessUnit[nal] >> 1) & 63;
        if (type < 32) {
            const bool firstSlice = (accessUnit[nal + 2] & 0x80) != 0;
            const bool idrSlice = type == 19 || type == 20;
            if (firstSlice == foundPicture || (foundPicture && idr != idrSlice)) return std::nullopt;
            foundPicture = true;
            idr = idrSlice;
        } else if (type >= 32 && type <= 34) {
            const auto parameter = accessUnit.subspan(current.offset, next.offset - current.offset);
            if (foundPicture || parameter.size() > 65536) return std::nullopt;
            if (type == 33 && !is8Bit444(accessUnit.subspan(nal + 2, next.offset - nal - 2))) return std::nullopt;
            parameterSets[type - 32] = parameter;
        }
        current = next;
    }
    if (!foundPicture || (!started_ && !idr)) return std::nullopt;

    prefix_.clear();
    const bool hasHeaders = std::all_of(parameterSets.begin(), parameterSets.end(),
                                        [](const auto& bytes) { return !bytes.empty(); });
    if (hasHeaders) {
        for (size_t i = 0; i < parameterSets.size(); ++i) {
            parameterSets_[i].assign(parameterSets[i].begin(), parameterSets[i].end());
        }
    } else if (idr) {
        // Partial headers cannot safely be combined with a possibly different parameter-set generation.
        if (!started_ || std::any_of(parameterSets.begin(), parameterSets.end(),
                                      [](const auto& bytes) { return !bytes.empty(); })) {
            return std::nullopt;
        }
        for (const auto& bytes : parameterSets_) {
            prefix_.insert(prefix_.end(), bytes.begin(), bytes.end());
        }
    } else if (std::any_of(parameterSets.begin(), parameterSets.end(),
                           [](const auto& bytes) { return !bytes.empty(); })) {
        return std::nullopt;
    }
    started_ = true;
    return std::span<const uint8_t>(prefix_);
}
}
