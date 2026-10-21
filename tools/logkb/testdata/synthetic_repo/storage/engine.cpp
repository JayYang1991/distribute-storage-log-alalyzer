#include "engine.h"
#include <cstdio>
#include <iostream>

#define STORAGE_LOG(level, fmt, ...) \
    fprintf(stderr, "[" #level "] " fmt "\n", ##__VA_ARGS__)

#define LOG_STREAM(level) std::cerr << "[" #level "] "

namespace storage {

int Engine::WriteBlock(const std::string& block_id, const char* buffer, size_t size) {
    if (size == 0) {
        STORAGE_LOG(WARN, "write empty block %s, skipping", block_id.c_str());
        return ERR_EMPTY_BLOCK;
    }

    if (disk_free_bytes_ < size) {
        STORAGE_LOG(ERROR, "disk full: free_bytes=%lu required=%lu block=%s",
                    disk_free_bytes_, size, block_id.c_str());
        return ERR_DISK_FULL;
    }

    if (!is_healthy_) {
        LOG_STREAM(ERROR) << "storage engine degraded, rejecting block=" << block_id
                          << " state=" << status_string_;
        return ERR_DEGRADED;
    }

    return 0;
}

} // namespace storage
