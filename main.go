package main

import (
	"context"
	"fmt"
	"io/ioutil"
	"os"
	"path/filepath"
	"sync"
)

// Secret represents a Kubernetes Secret
type Secret struct {
	Name            string
	ResourceVersion string
	Data            map[string][]byte
}

// SecretStore defines the interface to get secrets, either from cache or directly from API
type SecretStore interface {
	GetSecret(ctx context.Context, name string) (*Secret, error)
	GetSecretDirect(ctx context.Context, name string) (*Secret, error)
}

// InMemorySecretStore implements SecretStore with a cache and a direct API simulation
type InMemorySecretStore struct {
	mu            sync.RWMutex
	apiSecrets    map[string]*Secret
	cachedSecrets map[string]*Secret
}

func NewInMemorySecretStore() *InMemorySecretStore {
	return &InMemorySecretStore{
		apiSecrets:    make(map[string]*Secret),
		cachedSecrets: make(map[string]*Secret),
	}
}

func (s *InMemorySecretStore) GetSecret(ctx context.Context, name string) (*Secret, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	secret, exists := s.cachedSecrets[name]
	if !exists {
		return nil, fmt.Errorf("secret %s not found in cache", name)
	}
	return secret, nil
}

func (s *InMemorySecretStore) GetSecretDirect(ctx context.Context, name string) (*Secret, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	secret, exists := s.apiSecrets[name]
	if !exists {
		return nil, fmt.Errorf("secret %s not found in API", name)
	}
	return &Secret{
		Name:            secret.Name,
		ResourceVersion: secret.ResourceVersion,
		Data:            copyMap(secret.Data),
	}, nil
}

func (s *InMemorySecretStore) UpdateAPISecret(name string, data map[string][]byte, version string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apiSecrets[name] = &Secret{
		Name:            name,
		ResourceVersion: version,
		Data:            copyMap(data),
	}
}

func (s *InMemorySecretStore) UpdateCacheSecret(name string, secret *Secret) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cachedSecrets[name] = &Secret{
		Name:            secret.Name,
		ResourceVersion: secret.ResourceVersion,
		Data:            copyMap(secret.Data),
	}
}

func copyMap(src map[string][]byte) map[string][]byte {
	dst := make(map[string][]byte)
	for k, v := range src {
		dst[k] = append([]byte(nil), v...)
	}
	return dst
}

// DexConfigGenerator generates and writes the Dex configuration
type DexConfigGenerator struct {
	secretStore SecretStore
	configPath  string
	mu          sync.Mutex
}

func NewDexConfigGenerator(store SecretStore, configPath string) *DexConfigGenerator {
	return &DexConfigGenerator{
		secretStore: store,
		configPath:  configPath,
	}
}

// GenerateAndWriteConfig generates the Dex config and writes it atomically to the config path.
// To avoid race conditions and stale cache reads, it fetches the secret directly from the API
// or ensures the cache is fully synced with the expected resource version.
func (g *DexConfigGenerator) GenerateAndWriteConfig(ctx context.Context, expectedVersion string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	// Fetch the secret directly from the API to bypass any stale cache/informer lag
	secret, err := g.secretStore.GetSecretDirect(ctx, "argocd-secret")
	if err != nil {
		return fmt.Errorf("failed to fetch argocd-secret: %w", err)
	}

	// If an expected version is provided, ensure we have at least that version
	if expectedVersion != "" && secret.ResourceVersion < expectedVersion {
		return fmt.Errorf("fetched secret version %s is older than expected version %s", secret.ResourceVersion, expectedVersion)
	}

	clientSecret := string(secret.Data["dex.github.clientSecret"])

	// Generate the Dex configuration YAML
	configYAML := fmt.Sprintf(`
connector:
  type: github
  id: github
  name: GitHub
  config:
    clientID: some-client-id
    clientSecret: %s
`, clientSecret)

	// Write the configuration atomically to the file
	dir := filepath.Dir(g.configPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create directory: %w", err)
	}

	tmpFile, err := ioutil.TempFile(dir, "dex-config-*.yaml")
	if err != nil {
		return fmt.Errorf("failed to create temp file: %w", err)
	}
	defer func() {
		tmpFile.Close()
		os.Remove(tmpFile.Name())
	}()

	if _, err := tmpFile.Write([]byte(configYAML)); err != nil {
		return fmt.Errorf("failed to write to temp file: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		return fmt.Errorf("failed to sync temp file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("failed to close temp file: %w", err)
	}

	// Atomic rename
	if err := os.Rename(tmpFile.Name(), g.configPath); err != nil {
		return fmt.Errorf("failed to rename temp file to config path: %w", err)
	}

	return nil
}

func main() {
	fmt.Println("Starting Dex Configuration Generator simulation...")

	// Setup temp config path
	tmpDir, err := ioutil.TempDir("", "dex-test")
	if err != nil {
		fmt.Printf("Failed to create temp dir: %v\n", err)
		os.Exit(1)
	}
	defer os.RemoveAll(tmpDir)

	configPath := filepath.Join(tmpDir, "dex.config.yaml")

	store := NewInMemorySecretStore()
	generator := NewDexConfigGenerator(store, configPath)

	// 1. Initial secret setup
	initialData := map[string][]byte{"dex.github.clientSecret": []byte("secret-v1")}
	store.UpdateAPISecret("argocd-secret", initialData, "1")
	// Simulate cache having the same version
	store.UpdateCacheSecret("argocd-secret", &Secret{Name: "argocd-secret", ResourceVersion: "1", Data: initialData})

	// Generate config
	ctx := context.Background()
	if err := generator.GenerateAndWriteConfig(ctx, "1"); err != nil {
		fmt.Printf("Failed to generate config: %v\n", err)
		os.Exit(1)
	}

	content, err := ioutil.ReadFile(configPath)
	if err != nil {
		fmt.Printf("Failed to read config: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Initial Config:\n%s\n", string(content))

	// 2. Rotate secret in API (simulating Kubernetes update)
	updatedData := map[string][]byte{"dex.github.clientSecret": []byte("secret-v2")}
	store.UpdateAPISecret("argocd-secret", updatedData, "2")

	// Note: We do NOT update the cache immediately to simulate cache lag/race condition.
	// The generator should bypass the cache and read directly from the API.
	if err := generator.GenerateAndWriteConfig(ctx, "2"); err != nil {
		fmt.Printf("Failed to generate config with updated secret: %v\n", err)
		os.Exit(1)
	}

	updatedContent, err := ioutil.ReadFile(configPath)
	if err != nil {
		fmt.Printf("Failed to read updated config: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Updated Config:\n%s\n", string(updatedContent))

	fmt.Println("Simulation completed successfully!")
}