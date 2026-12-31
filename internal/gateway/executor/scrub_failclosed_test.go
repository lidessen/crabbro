package executor

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/clientid"
	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/secret"
)

func TestStartRecordDoesNotPersistBodyWhenSecretStoreIsLoose(t *testing.T) {
	const secretValue = "executor-secret-body-value"
	dir := filepath.Join(t.TempDir(), "secrets")
	sec := secret.New(dir)
	if err := sec.Set("key", secretValue); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sink := newRecordingSink()
	exec := &Executor{Secrets: sec, Sink: sink, CaptureMode: CapturePreview}
	rawBody := []byte(`{"authorization":"` + secretValue + `"}`)
	r := httptest.NewRequest(http.MethodPost, "http://example.test/v1/messages", nil)
	rec := exec.startRecord(r, nil, codec.IngressInfo{}, router.Signals{}, clientid.Identity{}, rawBody, time.Now())
	if rec == nil {
		t.Fatal("expected request record")
	}
	if rec.RequestBodyRef != "" {
		t.Fatalf("request body stored despite loose secret store: %q", rec.RequestBodyRef)
	}
	if len(sink.bodies) != 0 {
		t.Fatalf("secret-bearing request body persisted: %d bodies", len(sink.bodies))
	}
}
