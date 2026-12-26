// Package catalog keeps the stored file list of each account up to date.
package catalog

import (
	"context"
	"errors"
	"time"

	"trove/internal/storage"
	"trove/internal/store"
)

// fullListEvery repairs anything that changes alone would miss.
const fullListEvery = 24 * time.Hour

// Sync brings one account's file list up to date. Two syncs of the same
// account must not run at once.
func Sync(ctx context.Context, data *store.Store, accountID string, from storage.Adapter, now time.Time) error {
	state, err := data.SyncState(ctx, accountID)
	if err != nil {
		return err
	}
	if state.Cursor == "" || now.Sub(state.ListedAt) >= fullListEvery {
		return listEverything(ctx, data, accountID, from, now)
	}
	listAgain, err := applyChanges(ctx, data, accountID, from, state.Cursor, false)
	if listAgain || errors.Is(err, storage.ErrCursorExpired) {
		return listEverything(ctx, data, accountID, from, now)
	}
	return err
}

func listEverything(ctx context.Context, data *store.Store, accountID string, from storage.Adapter, now time.Time) error {
	// The cursor comes first, so a change made while listing is seen afterwards.
	cursor, err := from.Cursor(ctx)
	if err != nil {
		return err
	}
	var files []storage.File
	for token := ""; ; {
		page, err := from.List(ctx, token)
		if err != nil {
			return err
		}
		files = append(files, page.Files...)
		if token = page.Next; token == "" {
			break
		}
	}
	if err := data.ReplaceFiles(ctx, accountID, files, store.SyncState{Cursor: cursor, ListedAt: now}); err != nil {
		return err
	}
	_, err = applyChanges(ctx, data, accountID, from, cursor, true)
	return err
}

func applyChanges(ctx context.Context, data *store.Store, accountID string, from storage.Adapter, cursor string, justListed bool) (listAgain bool, err error) {
	for {
		changes, err := from.Changes(ctx, cursor)
		if err != nil {
			return listAgain, err
		}
		if changes.Cursor != cursor {
			found, err := data.ApplyChanges(ctx, accountID, changes, justListed)
			if err != nil {
				return listAgain, err
			}
			listAgain = listAgain || found
		}
		if !changes.More {
			return listAgain, nil
		}
		cursor = changes.Cursor
	}
}
