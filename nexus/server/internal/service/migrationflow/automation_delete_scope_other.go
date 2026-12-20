//go:build !linux

package migrationflow

// automationDeleteScope 非 Linux 环境仍由实际挂载检查拦截未能核实的目录。
func automationDeleteScope(identity, local string) string {
	return tjuptFeedDigest(identity, local)
}
