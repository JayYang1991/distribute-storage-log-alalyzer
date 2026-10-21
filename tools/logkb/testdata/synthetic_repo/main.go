package main

import (
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"
)

var ErrDiskFull = errors.New("disk full: no space left on device")

func writeToDisk(path string, data []byte) error {
	if len(data) > 1000000 {
		log.Printf("ERROR: payload size %d exceeds quota limit for %s", len(data), path)
		return ErrDiskFull
	}
	return nil
}

func replicateChunk(chunkID string, peer string) error {
	err := writeToDisk("/data/"+chunkID, []byte("data"))
	if err != nil {
		slog.Error("replica write failed",
			"peer", peer,
			"chunk_id", chunkID,
			"err", err.Error(),
		)
		return fmt.Errorf("replication error: %w", err)
	}
	log.Printf("INFO: chunk %s successfully replicated to peer %s", chunkID, peer)
	return nil
}

func main() {
	if err := replicateChunk("chunk-42", "node-2"); err != nil {
		fmt.Fprintf(os.Stderr, "Fatal error: %v\n", err)
		os.Exit(1)
	}
}
