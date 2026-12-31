package sandbox

import (
	"strings"
	"testing"
)

func TestResolveDockerSocketPriority(t *testing.T) {
	t.Setenv("DOCKER_HOST", "unix:///tmp/docker-host.sock")
	if got := resolveDockerSocket("unix:///tmp/explicit.sock"); got != "/tmp/explicit.sock" {
		t.Fatalf("explicit socket = %q", got)
	}
	if got := resolveDockerSocket("/tmp/raw.sock"); got != "/tmp/raw.sock" {
		t.Fatalf("raw explicit socket = %q", got)
	}
	if got := resolveDockerSocket(""); got != "/tmp/docker-host.sock" {
		t.Fatalf("DOCKER_HOST socket = %q", got)
	}
	t.Setenv("DOCKER_HOST", "tcp://127.0.0.1:2375")
	got := resolveDockerSocket("")
	if got == "" || strings.Contains(got, "tcp://") {
		t.Fatalf("fallback socket = %q", got)
	}
}
