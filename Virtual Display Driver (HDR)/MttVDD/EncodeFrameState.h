#pragma once

#include <cstdint>

namespace RemView {

struct SurfaceFacts {
    bool adapterMatches;
    bool hardwareProtected;
    bool sharedImport;
    bool codecAcceptsFormat;
};

enum class AdmissionResult {
    Accepted,
    WrongAdapter,
    Protected,
    CopyRequired,
    UnsupportedFormat,
};

constexpr AdmissionResult EvaluateAdmission(const SurfaceFacts& surface) noexcept
{
    if (surface.hardwareProtected) return AdmissionResult::Protected;
    if (!surface.adapterMatches) return AdmissionResult::WrongAdapter;
    if (!surface.codecAcceptsFormat) return AdmissionResult::UnsupportedFormat;
    if (!surface.sharedImport) return AdmissionResult::CopyRequired;
    return AdmissionResult::Accepted;
}

enum class SubmitResult {
    Busy,
    Accepted,
    AcceptedWithoutOutput,
};

// Owned by the swap-chain thread. Encoder workers deliver completion to that thread.
class FrameState {
public:
    explicit FrameState(std::uint64_t generation) noexcept : generation_(generation) {}

    bool CanAcquire() const noexcept { return !inputPending_; }

    void OnSubmit(SubmitResult result) noexcept
    {
        if (result != SubmitResult::Busy) {
            inputPending_ = true;
        }
    }

    void OnInputReadComplete(std::uint64_t generation) noexcept
    {
        if (generation == generation_) {
            inputPending_ = false;
        }
    }

private:
    std::uint64_t generation_;
    bool inputPending_ = false;
};

}  // namespace RemView
