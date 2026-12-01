#include "EncodeFrameState.h"

#include <cstdlib>
#include <iostream>
#include <string_view>

namespace {

using namespace RemView;

void Check(bool passed, const char* description)
{
    if (!passed) {
        std::cerr << description << '\n';
        std::exit(EXIT_FAILURE);
    }
}

void CheckAdmission()
{
    Check(EvaluateAdmission({true, false, true, true}) == AdmissionResult::Accepted,
        "matching unprotected shared texture with a supported format is admitted");
    Check(EvaluateAdmission({false, false, true, true}) == AdmissionResult::WrongAdapter,
        "texture from a different adapter is rejected");
    Check(EvaluateAdmission({true, true, true, true}) == AdmissionResult::Protected,
        "hardware-protected texture is rejected");
    Check(EvaluateAdmission({true, false, false, true}) == AdmissionResult::CopyRequired,
        "copy import is rejected");
    Check(EvaluateAdmission({true, false, true, false}) == AdmissionResult::UnsupportedFormat,
        "format requiring a conversion is rejected");
}

void CheckAcceptedSubmission()
{
    FrameState state{7};
    Check(state.CanAcquire(), "initial frame can be acquired");
    state.OnSubmit(SubmitResult::Accepted);
    Check(!state.CanAcquire(), "accepted frame remains in use");
    state.OnInputReadComplete(7);
    Check(state.CanAcquire(), "completed input allows the next acquire");
}

void CheckBusySubmission()
{
    FrameState state{7};
    state.OnSubmit(SubmitResult::Busy);
    Check(state.CanAcquire(), "busy encoder did not retain this input");
}

void CheckDelayedOutput()
{
    FrameState state{7};
    state.OnSubmit(SubmitResult::AcceptedWithoutOutput);
    Check(!state.CanAcquire(), "missing bitstream does not release accepted input");
    state.OnInputReadComplete(7);
    Check(state.CanAcquire(), "confirmed input completion releases delayed frame");
}

void CheckOldCompletion()
{
    FrameState state{7};
    state.OnSubmit(SubmitResult::Accepted);
    state.OnInputReadComplete(6);
    Check(!state.CanAcquire(), "old swap-chain completion cannot release current input");
}

}  // namespace

int main(int argc, char** argv)
{
    Check(argc == 2, "expected a test case name");
    const std::string_view name{argv[1]};
    if (name == "admission") CheckAdmission();
    else if (name == "accepted") CheckAcceptedSubmission();
    else if (name == "busy") CheckBusySubmission();
    else if (name == "delayed") CheckDelayedOutput();
    else if (name == "stale") CheckOldCompletion();
    else Check(false, "unrecognized test case");
}
