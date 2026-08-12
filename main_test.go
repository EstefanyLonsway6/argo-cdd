package main

import (
	"context"
	"io/ioutil"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDexConfigGenerator_StaleCacheBypass(t *testing.T) {
	tmpDir, err := ioutil.TempDir("", "dex-test-run")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	configPath := filepath.Join(tmpDir, "dex.config.yaml")

	store := NewInMemorySecretStore()
	generator := NewDexConfigGenerator(store, configPath)

	// 1. Initial secret setup
	initialData := map[string][]byte{"dex.github.clientSecret": []byte("secret-v1")}
	store.UpdateAPISecret("argocd-secret", initialData, "1")
	store.UpdateCacheSecret("argocd-secret", &Secret{Name: "argocd-secret", ResourceVersion: "1", Data: initialData})

	ctx := context.Background()
	if err := generator.GenerateAndWriteConfig(ctx, "1"); err != nil {
		t.Fatalf("failed to generate initial config: %v", err)
	}

	content, err := ioutil.ReadFile(configPath)
	if err != nil {
		t.Fatalf("failed to read config: %v", err)
	}
	if !strings.Contains(string(content), "secret-v1") {
		t.Errorf("expected config to contain secret-v1, got:\n%s", string(content))
	}

	// 2. Rotate secret in API, but keep cache stale (simulating informer lag)
	updatedData := map[string][]byte{"dex.github.clientSecret": []byte("secret-v2")}
	store.UpdateAPISecret("argocd-secret", updatedData, "2")

	// Generate config expecting version "2"
	if err := generator.GenerateAndWriteConfig(ctx, "2"); err != nil {
		t.Fatalf("failed to generate updated config: %v", err)
	}

	updatedContent, err := ioutil.ReadFile(configPath)
	if err != nil {
		t.Fatalf("failed to read updated config: %v", err)
	}
	if !strings.Contains(string(updatedContent), "secret-v2") {
		t.Errorf("expected config to contain secret-v2, got:\n%s", string(updatedContent))
	}
	if strings.Contains(string(updatedContent), "secret-v1") {
		t.Errorf("config still contains stale secret-v1")
	}
}