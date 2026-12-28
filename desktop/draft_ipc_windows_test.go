package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/tailscale/go-winio"
)

func TestShareDraftSecondProcess(t *testing.T) {
	name, config, err := shareEndpoint()
	if err != nil {
		t.Fatal(err)
	}
	if parent := os.Getenv("TAILSHARE_TEST_DRAFT_PARENT"); parent != "" {
		r, err := readDraft(os.Getenv("TAILSHARE_TEST_DRAFT_KIND"), os.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		if err := forwardSelection(name+"-draft-"+parent, r); err != nil {
			t.Fatal(err)
		}
		signalStaged()
		return
	}
	pid := fmt.Sprint(os.Getpid())
	l, err := winio.ListenPipe(name+"-draft-"+pid, config)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for _, d := range []sharedDraft{{Kind: "text", Value: strings.Repeat("<", 65536)}, {Kind: "link", Value: "https://example.org/проверка?q=x&v=1"}} {
		result := make(chan bool, 1)
		go func() {
			c, err := l.Accept()
			if err != nil {
				result <- false
				return
			}
			handleSelection(t.Context(), c, func(r *shareRequest) bool {
				valid := r != nil && r.Draft != nil && *r.Draft == d && len(r.Paths) == 0
				result <- valid
				return valid
			})
		}()
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestShareDraftSecondProcess$")
		cmd.Env = append(os.Environ(), "TAILSHARE_TEST_DRAFT_PARENT="+pid, "TAILSHARE_TEST_DRAFT_KIND="+d.Kind)
		cmd.Stdin = strings.NewReader(d.Value)
		out, err := cmd.Output()
		if err != nil || !strings.HasPrefix(string(out), "staged\n") || strings.Contains(string(out), d.Value) {
			t.Fatal("invalid acknowledgement", err)
		}
		select {
		case ok := <-result:
			if !ok {
				t.Fatal("changed request")
			}
		case <-time.After(time.Second):
			t.Fatal("missing request")
		}
	}
}
