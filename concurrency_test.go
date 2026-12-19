package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestInferenceLimit(t *testing.T) {
	defer inference.setLimit(defaultMaxConcurrency)
	raw, _ := json.Marshal(map[string][]byte{"config_yaml": []byte("auto-checkin: false")})
	if err := configurePlugin(raw); err != nil || inference.limit != 2 {
		t.Fatalf("omitted max-concurrency: limit=%d, err=%v", inference.limit, err)
	}
	apply := func(n string) error {
		raw, _ := json.Marshal(map[string][]byte{"config_yaml": []byte("auto-checkin: false\nmax-concurrency: " + n)})
		return configurePlugin(raw)
	}
	if apply("1") != nil || apply("-1") == nil {
		t.Fatal("configuration validation")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, id := range []string{"a", "b"} {
		if err := inference.acquire(ctx, id); err != nil {
			t.Fatal(err)
		}
		defer inference.release(id)
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if inference.acquire(stopped, "a") != context.Canceled {
		t.Fatal("exceeded credential limit")
	}
	result := make(chan error, 1)
	go func() { result <- inference.acquire(ctx, "a") }()
	if apply("0") != nil {
		t.Fatal("cannot disable limit")
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	inference.release("a")
}
