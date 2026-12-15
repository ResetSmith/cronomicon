package gitlab

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/ResetSmith/cronomicon/internal/reaction"
)

// PriorReactionWatches reads what each of an owner's reactions watches and
// since when, before a writer deletes the rows to insert them again
// (reaction.WatchFrom carries the moment across). `where` selects the owner's
// rows of `reactions`. Shared by sync's writer and the API's PUT, the two
// writers of the table.
func PriorReactionWatches(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, where string, args ...any) (map[string]reaction.Prior, error) {
	//nolint:gosec // `where` is one of the writers' own literals
	rows, err := q.QueryContext(ctx, `
		SELECT name, on_kind, on_name, on_outcome, include_workflow_children, COALESCE(watch_from, '')
		  FROM reactions WHERE `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read the reactions being replaced: %w", err)
	}
	defer rows.Close()
	out := map[string]reaction.Prior{}
	for rows.Next() {
		var name string
		var p reaction.Prior
		var children int
		if err := rows.Scan(&name, &p.OnKind, &p.OnName, &p.OnOutcome, &children, &p.From); err != nil {
			return nil, fmt.Errorf("read the reactions being replaced: %w", err)
		}
		p.IncludeWorkflowChildren = children == 1
		out[name] = p
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the reactions being replaced: %w", err)
	}
	return out, nil
}
