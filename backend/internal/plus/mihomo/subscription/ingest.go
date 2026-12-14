package subscription

import (
	"context"
	"fmt"
	"time"
)

// IngestResult describes one successful source refresh.
type IngestResult struct {
	SnapshotID int64
	Format     string
	NodeCount  int
	RuleCount  int
	SHA256     string
}

// Ingestor composes the shared safe fetcher, parser and plus-owned store.
type Ingestor struct {
	fetcher *Fetcher
	store   *Store
}

func NewIngestor(fetcher *Fetcher, store *Store) (*Ingestor, error) {
	if fetcher == nil {
		return nil, fmt.Errorf("nil subscription fetcher")
	}
	if store == nil {
		return nil, fmt.Errorf("nil subscription store")
	}
	return &Ingestor{fetcher: fetcher, store: store}, nil
}

func (i *Ingestor) Refresh(ctx context.Context, sourceID int64, subscriptionURL string) (IngestResult, error) {
	fetched, err := i.fetcher.Fetch(ctx, subscriptionURL)
	if err != nil {
		return IngestResult{}, err
	}
	document, err := Parse(fetched.Payload, fetched.ContentType)
	if err != nil {
		return IngestResult{}, fmt.Errorf("parse subscription: %w", err)
	}

	snapshotID, err := i.store.SaveSnapshot(ctx, SnapshotInput{
		SourceID:      sourceID,
		ContentType:   fetched.ContentType,
		Document:      document,
		PayloadSHA256: fetched.SHA256,
		FetchedAt:     time.Now().UTC(),
	})
	if err != nil {
		return IngestResult{}, err
	}
	return IngestResult{
		SnapshotID: snapshotID,
		Format:     document.Format,
		NodeCount:  len(document.Nodes),
		RuleCount:  len(document.Rules),
		SHA256:     fetched.SHA256,
	}, nil
}
