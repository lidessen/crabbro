package media

import (
	"encoding/base64"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
)

func TestDeepSeekVisionTokenGrid(t *testing.T) {
	for _, tc := range []struct {
		image RequestImage
		want  int
	}{
		{RequestImage{}, 1024},
		{RequestImage{Width: 100, Height: 100}, 184},
		{RequestImage{Width: 640, Height: 480}, 206},
		{RequestImage{Width: 800, Height: 800}, 422},
		{RequestImage{Width: 1224, Height: 1429}, 959},
		{RequestImage{Width: 9000, Height: 1}, 1024},
		{RequestImage{Width: 1, Height: 9000}, 1024},
	} {
		if got := DeepSeekImageTokens(tc.image); got != tc.want {
			t.Errorf("%dx%d estimated %d visual tokens, want %d", tc.image.Width, tc.image.Height, got, tc.want)
		}
	}
}

func TestExtractRequestImages(t *testing.T) {
	data := base64.StdEncoding.EncodeToString([]byte("unknown image"))
	doc := map[string]any{"messages": []any{map[string]any{"content": []any{
		map[string]any{"type": "image", "source": map[string]any{"type": "base64", "data": data}},
		map[string]any{"type": "text", "text": data},
	}}}}
	got := ExtractRequestImages(config.ProtocolAnthropic, doc)
	if len(got.Images) != 1 || got.TransportBytes != len(data) {
		t.Fatalf("images = %+v, want one image and %d transport bytes", got, len(data))
	}
	if tokens := EstimateTokens(got.Images, 7, "deepseek-flash", 0); tokens != 1031 {
		t.Fatalf("estimated tokens = %d, want 1031", tokens)
	}
}
