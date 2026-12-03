package api

import (
	"context"
	"sync"

	"github.com/google/uuid"
)

// ImageProvider retrieves a character image and its content identifier by ID.
type ImageProvider interface {
	GetCharImage(ctx context.Context, cardID uuid.UUID) ([]byte, error)
	GetCharImageID(ctx context.Context, cardID uuid.UUID) (string, error)
}

// CachedImage holds pre-computed image data.
type CachedImage struct {
	Data []byte
}

// ImageCache wraps an ImageProvider with an in-memory cache.
// Cache entries live forever until explicitly invalidated via Invalidate().
type ImageCache struct {
	provider ImageProvider
	mu       sync.RWMutex
	items    map[string]*CachedImage
	imageIDs map[string]string
}

func NewImageCache(provider ImageProvider) *ImageCache {
	return &ImageCache{
		provider: provider,
		items:    make(map[string]*CachedImage),
		imageIDs: make(map[string]string),
	}
}

// GetImageID returns the cached content identifier for a card's image.
func (c *ImageCache) GetImageID(ctx context.Context, cardID uuid.UUID) (string, error) {
	key := cardID.String()

	c.mu.RLock()
	if id, ok := c.imageIDs[key]; ok {
		c.mu.RUnlock()
		return id, nil
	}
	c.mu.RUnlock()

	id, err := c.provider.GetCharImageID(ctx, cardID)
	if err != nil {
		return "", err
	}

	c.mu.Lock()
	c.imageIDs[key] = id
	c.mu.Unlock()

	return id, nil
}

// Get returns the cached image or fetches from the provider and caches it.
func (c *ImageCache) Get(ctx context.Context, cardID uuid.UUID) (*CachedImage, error) {
	key := cardID.String()

	c.mu.RLock()
	if cached, ok := c.items[key]; ok {
		c.mu.RUnlock()
		return cached, nil
	}
	c.mu.RUnlock()

	imgData, err := c.provider.GetCharImage(ctx, cardID)
	if err != nil {
		return nil, err
	}

	// Fallback image is handled by the caller, we just cache whatever we got
	cached := &CachedImage{Data: imgData}

	c.mu.Lock()
	c.items[key] = cached
	c.mu.Unlock()

	return cached, nil
}

// Invalidate removes a specific character image from the cache.
func (c *ImageCache) Invalidate(cardID uuid.UUID) {
	key := cardID.String()
	c.mu.Lock()
	delete(c.items, key)
	delete(c.imageIDs, key)
	c.mu.Unlock()
}

// InvalidateAll clears the entire cache.
func (c *ImageCache) InvalidateAll() {
	c.mu.Lock()
	c.items = make(map[string]*CachedImage)
	c.imageIDs = make(map[string]string)
	c.mu.Unlock()
}
