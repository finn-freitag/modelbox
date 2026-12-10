//go:build !unix

package node

func diskUsage(string) (free, total int64) { return 0, 0 }
