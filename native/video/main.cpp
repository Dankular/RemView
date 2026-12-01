#include "dxgi_capture.h"
#include "vpl_encoder.h"
#include "wire.h"

#include <algorithm>
#include <array>
#include <atomic>
#include <charconv>
#include <chrono>
#include <condition_variable>
#include <cstdio>
#include <fcntl.h>
#include <io.h>
#include <mutex>
#include <optional>
#include <string_view>
#include <thread>

namespace {
using namespace remview;
using Clock = std::chrono::steady_clock;
using namespace std::chrono_literals;
std::atomic<bool> stopping = false;

BOOL WINAPI consoleStop(DWORD signal) {
    if (signal != CTRL_C_EVENT && signal != CTRL_BREAK_EVENT && signal != CTRL_CLOSE_EVENT) return FALSE;
    stopping.store(true);
    return TRUE;
}

unsigned parseNumber(std::string_view input, unsigned min, unsigned max) {
    unsigned value = 0;
    const auto parsed = std::from_chars(input.data(), input.data() + input.size(), value);
    if (parsed.ec != std::errc{} || parsed.ptr != input.data() + input.size() || value < min || value > max) {
        throw std::runtime_error("Numeric argument is out of range");
    }
    return value;
}

std::string utf8(std::wstring_view input) {
    if (input.empty()) return {};
    const auto size = static_cast<int>(input.size());
    const int bytes = WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, input.data(), size, nullptr, 0, nullptr, nullptr);
    if (bytes == 0) throw DxError("Convert monitor name to UTF-8", HRESULT_FROM_WIN32(GetLastError()));
    std::string result(static_cast<size_t>(bytes), '\0');
    if (!WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, input.data(), size, result.data(), bytes, nullptr, nullptr)) {
        throw DxError("Convert monitor name to UTF-8", HRESULT_FROM_WIN32(GetLastError()));
    }
    return result;
}

struct Options {
    std::wstring monitor;
    unsigned fps = 60;
    unsigned bitrate = 12000;
    unsigned frames = 0;
    unsigned idleMs = 0;
    bool list = false;
    bool help = false;
};

Options options(int argc, wchar_t** argv) {
    Options result;
    for (int index = 1; index < argc; ++index) {
        const std::wstring_view flag = argv[index];
        if (flag == L"--help") { result.help = true; continue; }
        if (flag == L"--list-monitors") { result.list = true; continue; }
        if (index + 1 == argc) throw std::runtime_error("Missing value for " + utf8(flag));
        const std::wstring_view value = argv[++index];
        if (flag == L"--monitor") result.monitor = value;
        else if (flag == L"--fps") result.fps = parseNumber(utf8(value), 1, 240);
        else if (flag == L"--bitrate-kbps") result.bitrate = parseNumber(utf8(value), 100, 60000);
        else if (flag == L"--frames") result.frames = parseNumber(utf8(value), 1, 0xffffffffu);
        else if (flag == L"--idle-timeout-ms") result.idleMs = parseNumber(utf8(value), 1, 600000);
        else throw std::runtime_error("Unknown argument " + utf8(flag));
    }
    return result;
}

class ControlPipe {
public:
    ControlPipe() : pipe_(GetStdHandle(STD_INPUT_HANDLE)) {
        if (GetFileType(pipe_) != FILE_TYPE_PIPE) pipe_ = nullptr;
    }
    void poll(bool& idr, std::optional<unsigned>& bitrate) {
        if (!pipe_) return;
        DWORD pending = 0;
        if (!PeekNamedPipe(pipe_, nullptr, 0, nullptr, &pending, nullptr)) {
            pipe_ = nullptr;
            return;
        }
        if (!pending) return;
        char buffer[256];
        DWORD read = 0;
        if (!ReadFile(pipe_, buffer, std::min<DWORD>(pending, sizeof(buffer)), &read, nullptr)) {
            pipe_ = nullptr;
            return;
        }
        for (DWORD index = 0; index < read; ++index) {
            const char value = buffer[index];
            if (value == '\n') {
                if (!overlong_) {
                    if (command_.ends_with('\r')) command_.pop_back();
                    if (command_ == "idr") idr = true;
                    else if (command_.starts_with("bitrate ")) {
                        try {
                            bitrate = parseNumber(std::string_view(command_).substr(8), 100, 60000);
                        } catch (const std::runtime_error&) {
                            std::fputs("Ignored out-of-range bitrate command\n", stderr);
                        }
                    } else if (!command_.empty()) {
                        std::fputs("Ignored unknown capture control\n", stderr);
                    }
                }
                command_.clear();
                overlong_ = false;
            } else if (command_.size() < 64) {
                command_.push_back(value);
            } else {
                overlong_ = true;
            }
        }
    }
private:
    HANDLE pipe_;
    std::string command_;
    bool overlong_ = false;
};

class AccessUnitWriter {
public:
    struct Buffer {
        std::vector<uint8_t> storage = std::vector<uint8_t>(bitstreamCapacity);
        std::span<const uint8_t> accessUnit;
    };
    AccessUnitWriter() : worker_(&AccessUnitWriter::writeLoop, this) {}
    ~AccessUnitWriter() { finish(); }

    Buffer* next() {
        std::lock_guard lock(mutex_);
        if (queued_ == buffers_.size()) return nullptr;
        return &buffers_[(consumer_ + queued_) % buffers_.size()];
    }
    void publish(Buffer& buffer, std::span<const uint8_t> accessUnit) {
        {
            std::lock_guard lock(mutex_);
            buffer.accessUnit = accessUnit;
            ++queued_;
            highWater_ = std::max(highWater_, queued_);
        }
        changed_.notify_one();
    }
    bool failed() const { return failed_; }
    size_t written() const { return written_; }
    size_t highWater() const { return highWater_; }
    void finish() {
        {
            std::lock_guard lock(mutex_);
            finished_ = true;
        }
        changed_.notify_one();
        if (worker_.joinable()) worker_.join();
    }
private:
    static bool write(std::span<const uint8_t> bytes) {
        return bytes.empty() || std::fwrite(bytes.data(), 1, bytes.size(), stdout) == bytes.size();
    }
    void writeLoop() {
        while (true) {
            std::span<const uint8_t> accessUnit;
            {
                std::unique_lock lock(mutex_);
                changed_.wait(lock, [&] { return finished_ || queued_ != 0; });
                if (queued_ == 0) return;
                accessUnit = buffers_[consumer_].accessUnit;
            }
            const auto prefix = stream_.prepare(accessUnit);
            if (!prefix) {
                std::fputs("Encoder produced an invalid Annex B access unit or omitted startup headers\n", stderr);
                failed_.store(true);
                return;
            }
            const auto length = lengthPrefix(static_cast<uint32_t>(prefix->size() + accessUnit.size()));
            if (!write(length) || !write(*prefix) || !write(accessUnit) || std::fflush(stdout) != 0) {
                std::fputs("Writing the compressed access unit failed\n", stderr);
                failed_.store(true);
                return;
            }
            {
                std::lock_guard lock(mutex_);
                consumer_ = (consumer_ + 1) % buffers_.size();
                --queued_;
            }
            ++written_;
        }
    }

    HevcStream stream_;
    std::array<Buffer, 3> buffers_;
    std::mutex mutex_;
    std::condition_variable changed_;
    size_t consumer_ = 0;
    size_t queued_ = 0;
    size_t highWater_ = 0;
    bool finished_ = false;
    std::atomic<bool> failed_ = false;
    std::atomic<size_t> written_ = 0;
    std::thread worker_;
};

class Histogram {
public:
    void record(Clock::duration elapsed) {
        const auto micros = std::chrono::duration_cast<std::chrono::microseconds>(elapsed).count();
        ++bins_[std::min<size_t>(static_cast<size_t>(micros) / 50, bins_.size() - 1)];
        ++samples_;
    }
    unsigned percentile95() const {
        if (!samples_) return 0;
        const uint64_t cutoff = (samples_ * 95 + 99) / 100;
        uint64_t running = 0;
        for (size_t index = 0; index < bins_.size(); ++index) {
            running += bins_[index];
            if (running >= cutoff) return static_cast<unsigned>((index + 1) * 50);
        }
        return 0;
    }
private:
    std::array<uint64_t, 1000> bins_{};
    uint64_t samples_ = 0;
};

int capture(const Monitor& monitor, const Options& configured) {
    DxgiCapture desktop(monitor);
    std::fprintf(stderr, "Capture %s, adapter %08lX:%08lX, %ux%u, rotation %u, format %u, color space %u\n",
                 utf8(monitor.name).c_str(), static_cast<unsigned long>(desktop.adapterLuid.HighPart),
                 static_cast<unsigned long>(desktop.adapterLuid.LowPart), desktop.description.ModeDesc.Width,
                 desktop.description.ModeDesc.Height, unsigned(desktop.description.Rotation),
                 unsigned(desktop.description.ModeDesc.Format), unsigned(desktop.colorSpace));
    if (_setmode(_fileno(stdout), _O_BINARY) == -1) throw std::runtime_error("Cannot set stdout to binary mode");
    SetConsoleCtrlHandler(consoleStop, TRUE);
    LARGE_INTEGER frequency{};
    if (!QueryPerformanceFrequency(&frequency) || frequency.QuadPart < 1) throw std::runtime_error("QPC is unavailable");
    AccessUnitWriter output;
    ControlPipe controls;
    std::unique_ptr<VplEncoder> encoder;
    auto lastOutput = Clock::now();
    // Nominal capture interval tracks DXGI's QPC clock. Half a millisecond of tolerance handles compositor jitter.
    const uint64_t ticksPerFrame = static_cast<uint64_t>(frequency.QuadPart) / configured.fps;
    const uint64_t tolerance = std::min(ticksPerFrame / 10, static_cast<uint64_t>(frequency.QuadPart) / 2000);
    const auto refresh = monitor.refreshRate;
    // DisplayConfig can report 60.003 Hz for a nominal 60 Hz mode. Let
    // Desktop Duplication pace modes within 100 ppm of the requested rate.
    const uint64_t target = uint64_t(configured.fps) * refresh.Denominator;
    const bool limitCadence = !refresh.Numerator || !refresh.Denominator ||
        uint64_t(refresh.Numerator) * 10000 > target * 10001;
    std::fprintf(stderr, "Display refresh %u/%u Hz, software cadence limit %s\n",
                 refresh.Numerator, refresh.Denominator, limitCadence ? "enabled" : "disabled");
    uint64_t nextPresent = 0;
    uint64_t firstPresent = 0;
    uint64_t changedFrames = 0;
    uint64_t pointerOnly = 0;
    uint64_t captureTimeouts = 0;
    uint64_t cadenceDrops = 0;
    uint64_t busyDrops = 0;
    uint64_t backlogDrops = 0;
    uint64_t protectedMasked = 0;
    uint64_t accumulatedDrops = 0;
    size_t maximumAuBytes = 0;
    unsigned sent = 0;
    unsigned bitrate = configured.bitrate;
    bool forceIdr = true;
    std::optional<unsigned> newBitrate;
    Histogram acquire;
    Histogram captureWork;
    Histogram sourceRead;
    Histogram encode;
    const auto started = Clock::now();

    while (!stopping.load() && !output.failed() && (!configured.frames || sent < configured.frames)) {
        if (configured.idleMs && Clock::now() - lastOutput >= std::chrono::milliseconds(configured.idleMs)) break;
        controls.poll(forceIdr, newBitrate);
        if (newBitrate) {
            if (*newBitrate != bitrate && encoder && !encoder->resetBitrate(*newBitrate)) encoder.reset();
            forceIdr = forceIdr || *newBitrate != bitrate;
            bitrate = *newBitrate;
            newBitrate.reset();
        }
        const auto waitStart = Clock::now();
        FrameLease frame(*desktop.duplication.Get());
        const auto acquired = Clock::now();
        acquire.record(acquired - waitStart);
        if (stopping.load()) break;
        if (!frame.texture) { ++captureTimeouts; continue; }
        if (!frame.info.LastPresentTime.QuadPart) { ++pointerOnly; continue; }
        if (frame.info.ProtectedContentMaskedOut) ++protectedMasked;
        if (frame.info.AccumulatedFrames > 1) accumulatedDrops += frame.info.AccumulatedFrames - 1;
        ++changedFrames;
        auto present = static_cast<uint64_t>(frame.info.LastPresentTime.QuadPart);
        if (!firstPresent) firstPresent = present;
        if (limitCadence && present + tolerance < nextPresent && !forceIdr) { ++cadenceDrops; continue; }
        auto* buffer = output.next();
        if (!buffer) { ++backlogDrops; continue; }
        const auto encodeStart = Clock::now();
        const bool firstEncode = !encoder;
        if (firstEncode) {
            D3D11_TEXTURE2D_DESC desc{};
            frame.texture->GetDesc(&desc);
            std::fprintf(stderr, "Acquired texture %ux%u DXGI format %u bind flags 0x%x misc flags 0x%x\n",
                         desc.Width, desc.Height, unsigned(desc.Format), desc.BindFlags, desc.MiscFlags);
            encoder = std::make_unique<VplEncoder>(desktop, desc, configured.fps, bitrate);
        }
        const uint64_t elapsed = present - firstPresent;
        const auto qpcHz = static_cast<uint64_t>(frequency.QuadPart);
        const uint64_t timestamp = (elapsed / qpcHz) * 90000 + (elapsed % qpcHz) * 90000 / qpcHz;
        EncodeTiming timing;
        auto accessUnit = encoder->encode(frame, buffer->storage, timestamp, forceIdr, timing);
        frame.release();
        if (!sent && !accessUnit.empty()) {
            // First hardware submission can stall. Refresh the startup IDR when
            // the desktop moved during that interval, preserving static desktops.
            FrameLease latest(*desktop.duplication.Get(), 0);
            if (latest.texture && latest.info.LastPresentTime.QuadPart > frame.info.LastPresentTime.QuadPart) {
                std::vector<uint8_t> fallback(accessUnit.begin(), accessUnit.end());
                const auto replacement = encoder->encode(latest, buffer->storage, 0, true, timing);
                if (!replacement.empty()) {
                    firstPresent = present = latest.info.LastPresentTime.QuadPart;
                    accessUnit = replacement;
                } else {
                    std::copy(fallback.begin(), fallback.end(), buffer->storage.begin());
                    accessUnit = std::span(buffer->storage).first(fallback.size());
                }
            }
        }
        if (!firstEncode && !accessUnit.empty()) {
            captureWork.record(encodeStart - acquired);
            sourceRead.record(timing.sourceRead);
            encode.record(timing.hardwareEncode);
        }
        if (accessUnit.empty()) { ++busyDrops; continue; }
        maximumAuBytes = std::max(maximumAuBytes, accessUnit.size());
        output.publish(*buffer, accessUnit);
        forceIdr = false;
        ++sent;
        lastOutput = Clock::now();
        nextPresent = nextPresent == 0 || present > nextPresent + ticksPerFrame
                      ? present + ticksPerFrame : nextPresent + ticksPerFrame;
    }
    output.finish();
    const double seconds = std::chrono::duration<double>(Clock::now() - started).count();
    std::fprintf(stderr, "Capture totals changed=%llu unique=%zu pointer-only=%llu wait-timeout=%llu cadence-drop=%llu "
                 "busy-drop=%llu stdout-backlog-drop=%llu DXGI-accumulated=%llu protected-masked=%llu stdout-queue-high-water=%zu max-au-bytes=%zu "
                 "acquire-p95-us=%u capture-bookkeeping-p95-us=%u source-read-p95-us=%u encode-p95-us=%u elapsed-s=%.3f\n",
                 static_cast<unsigned long long>(changedFrames), output.written(), static_cast<unsigned long long>(pointerOnly),
                 static_cast<unsigned long long>(captureTimeouts), static_cast<unsigned long long>(cadenceDrops),
                 static_cast<unsigned long long>(busyDrops), static_cast<unsigned long long>(backlogDrops),
                 static_cast<unsigned long long>(accumulatedDrops), static_cast<unsigned long long>(protectedMasked),
                 output.highWater(), maximumAuBytes, acquire.percentile95(), captureWork.percentile95(), sourceRead.percentile95(),
                 encode.percentile95(), seconds);
    if (output.failed()) return 1;
    if (configured.frames && sent < configured.frames && !stopping.load()) return 3;
    return 0;
}
}

int wmain(int argc, wchar_t** argv) {
    try {
        const auto configured = options(argc, argv);
        if (configured.help) {
            std::puts("remview-capture --list-monitors\n"
                      "remview-capture --monitor <GDI name> [--fps 60] [--bitrate-kbps 12000] [--frames N] [--idle-timeout-ms MS]");
            return 0;
        }
        if (!configured.list && configured.monitor.empty()) throw std::runtime_error("Specify --monitor or --list-monitors");
        const auto monitors = remview::activeMonitors();
        if (configured.list) {
            for (const auto& monitor : monitors) std::puts(utf8(monitor.name).c_str());
            return 0;
        }
        const auto chosen = std::find_if(monitors.begin(), monitors.end(), [&](const Monitor& monitor) {
            return _wcsicmp(monitor.name.c_str(), configured.monitor.c_str()) == 0;
        });
        if (chosen == monitors.end()) throw DxError("Find selected active monitor", DXGI_ERROR_NOT_FOUND);
        return capture(*chosen, configured);
    } catch (const remview::DxError& error) {
        std::fprintf(stderr, "%s\n", error.what());
        switch (error.result) {
        case DXGI_ERROR_ACCESS_LOST:
        case DXGI_ERROR_NOT_FOUND:
        case DXGI_ERROR_DEVICE_REMOVED:
        case DXGI_ERROR_DEVICE_RESET:
        case DXGI_ERROR_SESSION_DISCONNECTED:
        case DXGI_ERROR_NOT_CURRENTLY_AVAILABLE:
        case E_ACCESSDENIED:
            return 75;
        default:
            return 1;
        }
    } catch (const std::exception& error) {
        std::fprintf(stderr, "%s\n", error.what());
        return 1;
    }
}
