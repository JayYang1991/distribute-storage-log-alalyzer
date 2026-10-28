package diagnosis

import "dist-log-analyzer/internal/diagnostictools"

type ToolDefinition = diagnostictools.ToolDefinition

func ToolCatalog() []ToolDefinition { return diagnostictools.ToolCatalog() }
func CompactToolCatalog(catalog []ToolDefinition) []ToolDefinition {
	return diagnostictools.CompactToolCatalog(catalog)
}
func FindTool(catalog []ToolDefinition, name string) *ToolDefinition {
	return diagnostictools.FindTool(catalog, name)
}
func unwrapToolParams(data []byte) []byte { return diagnostictools.UnwrapToolParams(data) }
