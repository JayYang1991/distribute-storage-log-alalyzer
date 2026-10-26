package main

import (
	"context"
	"dist-log-analyzer/internal/logdata"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func analyzeLog(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("analyze-log", flag.ContinueOnError)
	flags.SetOutput(out)
	input := flags.String("input", "", "input log path")
	dir := flags.String("output-dir", "analysis-output", "cache/result directory")
	query := flags.String("query", "", "literal query or regular expression")
	regex := flags.Bool("regex", false, "use RE2 regular expression")
	level := flags.String("level", "ALL", "log level")
	start := flags.String("start", "", "inclusive start timestamp")
	end := flags.String("end", "", "inclusive end timestamp")
	zone := flags.String("timezone", "UTC", "IANA log timezone")
	if e := flags.Parse(args); e != nil {
		return e
	}
	if *input == "" || flags.NArg() != 0 {
		return fmt.Errorf("analyze-log requires --input FILE and no positional arguments")
	}
	path, e := filepath.Abs(*input)
	if e != nil {
		return e
	}
	info, e := os.Stat(path)
	if e != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("input must be a regular file")
	}
	output, e := filepath.Abs(*dir)
	if e != nil {
		return e
	}
	result, resultPath, e := logdata.RunCached(ctx, path, output, fmt.Sprintf("%s:%d:%d", path, info.Size(), info.ModTime().UnixNano()), logdata.ScanOptions{Query: *query, Regex: *regex, Level: *level, StartTime: *start, EndTime: *end, Timezone: *zone})
	if e != nil {
		return e
	}
	return json.NewEncoder(out).Encode(map[string]any{"result": result, "result_path": resultPath})
}
