package sandbox

import (
	"encoding/binary"
	"testing"
)

func dockerFrame(stream byte, payload string) []byte {
	out := make([]byte, 8+len(payload))
	out[0] = stream
	binary.BigEndian.PutUint32(out[4:8], uint32(len(payload)))
	copy(out[8:], payload)
	return out
}

func TestDemuxDockerStream(t *testing.T) {
	raw := append(dockerFrame(1, "hello\n"), dockerFrame(2, "bad\n")...)
	stdout, stderr := demuxDockerStream(raw, 1024)
	if stdout != "hello\n" || stderr != "bad\n" {
		t.Fatalf("stdout=%q stderr=%q", stdout, stderr)
	}
	if stdout, stderr := demuxDockerStream([]byte("plain output"), 1024); stdout != "plain output" || stderr != "" {
		t.Fatalf("raw fallback stdout=%q stderr=%q", stdout, stderr)
	}
	if stdout, _ := demuxDockerStream(dockerFrame(1, "abcdef"), 3); stdout != "abc\n... (output truncated)" {
		t.Fatalf("truncate stdout=%q", stdout)
	}
}
