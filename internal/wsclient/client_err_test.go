package wsclient

import (
	"context"
	"testing"
	"time"
)

// TestDial_badURL 非法地址报错。
func TestDial_badURL(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, _, err := Dial(ctx, "not-a-url", DialOptions{})
	if err == nil {
		t.Fatal("expected error")
	}
}
