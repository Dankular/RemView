#pragma once

#include "dxgi_capture.h"
#include <cstring>

namespace remview {
class Module {
public:
    Module() : dll_(LoadLibraryExW(L"libvpl.dll", nullptr, LOAD_LIBRARY_SEARCH_SYSTEM32)) {
        if (!dll_) throw DxError("Load system oneVPL dispatcher (libvpl.dll)", HRESULT_FROM_WIN32(GetLastError()));
    }
    Module(const Module&) = delete;
    Module& operator=(const Module&) = delete;
    ~Module() { FreeLibrary(dll_); }
    template<typename Function>
    Function symbol(const char* name) const {
        const auto raw = GetProcAddress(dll_, name);
        if (!raw) throw std::runtime_error(std::string("System oneVPL dispatcher is missing ") + name);
        Function entry;
        static_assert(sizeof(entry) == sizeof(raw));
        std::memcpy(&entry, &raw, sizeof(entry));
        return entry;
    }
private:
    HMODULE dll_;
};
}
