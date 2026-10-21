#pragma once
#include <string>

namespace storage {

enum ErrorCode {
    ERR_OK = 0,
    ERR_EMPTY_BLOCK = 1001,
    ERR_DISK_FULL = 1002,
    ERR_DEGRADED = 1003,
};

class Engine {
public:
    int WriteBlock(const std::string& block_id, const char* buffer, size_t size);

private:
    size_t disk_free_bytes_ = 1024 * 1024;
    bool is_healthy_ = true;
    std::string status_string_ = "HEALTHY";
};

} // namespace storage
