package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"
)

type testKeyring map[string]string

func (k testKeyring) save(_ context.Context, id, value string) error { k[id] = value; return nil }
func (k testKeyring) load(_ context.Context, id string) (string, error) {
	if v, ok := k[id]; ok {
		return v, nil
	}
	return "", errRecoveryKeyring
}
func (k testKeyring) forget(_ context.Context, id string) error { delete(k, id); return nil }

func TestNativeDisposableKeyring(t *testing.T) {
	if os.Getenv("SOVREL_DISPOSABLE_KEYRING") != "1" {
		t.Skip("requires a disposable OS account")
	}
	store := nativeCredentials()
	if store == nil {
		t.Fatal("native store missing")
	}
	ctx := t.Context()
	token := make([]byte, 32)
	rand.Read(token)
	id := hex.EncodeToString(token)
	if _, err := store.load(ctx, id); err == nil {
		t.Fatal("unexpected item")
	}
	for _, v := range []string{"jetable αβγ  🔐 trailing space  ", "a replacement for a temporary item"} {
		if err := store.save(ctx, id, v); err != nil {
			t.Fatal(err)
		}
		if got, err := store.load(ctx, id); err != nil || got != v {
			t.Fatal("credential did not round-trip")
		}
	}
	if err := store.forget(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := store.load(ctx, id); err == nil {
		t.Fatal("item not deleted")
	}
}
