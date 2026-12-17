package setup

import (
	"bytes"
	"strings"
	"testing"
)

func TestPrompter(t *testing.T) {
	var out bytes.Buffer
	p := NewPrompter(strings.NewReader("y\n\nN\nyes\na\n"), &out, false)
	want := []bool{true, false, false, true, true, true, true} // after "a", no more reads
	for i, w := range want {
		got, err := p.Confirm("q")
		if err != nil || got != w {
			t.Fatalf("answer %d = %v, %v; want %v", i, got, err, w)
		}
	}
	if !strings.Contains(out.String(), "q [y/N/a] ") {
		t.Errorf("question not printed: %q", out.String())
	}
}

func TestPrompterEndOfInputIsNo(t *testing.T) {
	p := NewPrompter(strings.NewReader(""), &bytes.Buffer{}, false)
	if ok, err := p.Confirm("q"); ok || err != nil {
		t.Fatalf("= %v, %v", ok, err)
	}
}

func TestPrompterYes(t *testing.T) {
	p := NewPrompter(strings.NewReader(""), &bytes.Buffer{}, true)
	if ok, _ := p.Confirm("q"); !ok {
		t.Fatal("-yes must accept without reading")
	}
}
