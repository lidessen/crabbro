package router

import "github.com/lidessen/crabbro/internal/gateway/protocol"

// NormalizeModelName removes recognized client annotations from a model name.
func NormalizeModelName(raw string) string {
	return protocol.NormalizeModelName(raw)
}
