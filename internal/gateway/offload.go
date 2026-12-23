package gateway

import (
	"net/http"

	"github.com/lidessen/crabbro/internal/gateway/inproc"
	"github.com/lidessen/crabbro/internal/gateway/reqattr"
	"github.com/lidessen/crabbro/internal/shared"
)

// MaxRequestBody returns the configured gateway ingress body limit.
func (g *Gateway) MaxRequestBody() int64 {
	if g != nil && g.maxBody > 0 {
		return g.maxBody
	}
	return shared.DefaultMaxGatewayRequestBody
}

// Offload invokes the gateway without passing through its external listener or
// token authentication. The request must already be isolated by the caller.
func (g *Gateway) Offload(req *http.Request) (*http.Response, error) {
	attrs := reqattr.Extract(req, g.trustedProxies)
	inReq := req.WithContext(reqattr.WithContext(req.Context(), attrs))
	return inproc.PipeResponse(inReq, g.serveIngress)
}
