package frontend

import (
	"bytes"
	"io"
	"os"
	"testing"
)

// The panel shows its own copy of the API reference: go:embed cannot reach
// outside this directory. The copy silently fell behind docs/ once already.
func TestAPIReferenceMatchesDocs(t *testing.T) {
	for _, name := range []string{"API.md", "API.en.md"} {
		want, err := os.ReadFile("../../docs/" + name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := FS().Open("docs/" + name)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs: run  cp docs/%s internal/frontend/www/docs/", name, name)
		}
	}
}
