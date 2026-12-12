package provider

import (
	"context"
	"sync"
	"time"

	"github.com/undeadops/yolo/internal/config"
)

const (
	catalogTimeout = 4 * time.Second
	retryAfter     = 5 * time.Minute // do not hammer a server that would not answer
)

// Catalog remembers what servers report about their models, so the context
// window and vision support need no configuration. It only asks
// OpenAI-compatible providers.
type Catalog struct {
	mu       sync.Mutex
	onUpdate func()
	models   map[string]map[string]ModelInfo // provider id -> model id -> info
	tried    map[string]time.Time
	loading  map[string]bool
}

func NewCatalog() *Catalog {
	return &Catalog{models: map[string]map[string]ModelInfo{}, tried: map[string]time.Time{}, loading: map[string]bool{}}
}

// SetOnUpdate sets a function to run after new information arrives, so a UI
// can redraw. It is safe to call while lookups are running.
func (c *Catalog) SetOnUpdate(fn func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onUpdate = fn
}

// Info returns what is known about a model; ok is false until the provider
// has answered (or if it never reports the model).
func (c *Catalog) Info(providerID, modelID string) (ModelInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	info, ok := c.models[providerID][modelID]
	return info, ok
}

// Seed records known models for a provider and counts it as already asked, so
// Refresh does not contact the server. Tests and fixed setups use it.
func (c *Catalog) Seed(providerID string, infos []ModelInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	byID := make(map[string]ModelInfo, len(infos))
	for _, m := range infos {
		byID[m.ID] = m
	}
	c.models[providerID] = byID
	c.tried[providerID] = time.Now()
}

// Refresh asks a provider about its models, once per retryAfter. It blocks up
// to a few seconds and ignores failures: the answer is a convenience.
func (c *Catalog) Refresh(ctx context.Context, providerID string, p config.Provider) {
	if !c.begin(providerID, p) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	infos, err := DiscoverModelInfo(ctx, p)
	c.finish(providerID, infos, err)
}

// RefreshAsync is Refresh in the background, for callers that must not wait.
func (c *Catalog) RefreshAsync(providerID string, p config.Provider) {
	go c.Refresh(context.Background(), providerID, p)
}

func (c *Catalog) begin(providerID string, p config.Provider) bool {
	if p.Type != config.TypeOpenAICompat {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loading[providerID] || time.Since(c.tried[providerID]) < retryAfter {
		return false
	}
	c.loading[providerID] = true
	c.tried[providerID] = time.Now()
	return true
}

func (c *Catalog) finish(providerID string, infos []ModelInfo, err error) {
	c.mu.Lock()
	c.loading[providerID] = false
	if err == nil {
		byID := make(map[string]ModelInfo, len(infos))
		for _, m := range infos {
			byID[m.ID] = m
		}
		c.models[providerID] = byID
	}
	notify := c.onUpdate
	c.mu.Unlock()
	if err == nil && notify != nil {
		notify()
	}
}
