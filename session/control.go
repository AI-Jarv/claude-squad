package session

import (
	"errors"
	"fmt"
	"time"

	"claude-squad/session/tmux"
)

// ControlRegistered reads one exact generation under the same state lock used by
// the dashboard. Only a changed row is persisted. Neighbors are never instantiated.
func (s *Storage) ControlRegistered(title string, expected time.Time, apply func(*InstanceData) error) error {
	err := s.mutate(func(rows []InstanceData) ([]InstanceData, error) {
		var row *InstanceData
		for i := range rows {
			if tmux.SessionName(rows[i].Title) == tmux.SessionName(title) {
				if row != nil {
					return nil, fmt.Errorf("ambiguous native session name for %q", title)
				}
				row = &rows[i]
			}
		}
		if row == nil || row.Title != title {
			return nil, ErrInstanceNotFound
		}
		if row.CreatedAt.IsZero() || (!expected.IsZero() && !row.CreatedAt.Equal(expected)) {
			return nil, ErrInstanceReplaced
		}
		if row.Creating {
			return nil, ErrInstanceCreating
		}
		before := *row
		if err := apply(row); err != nil {
			return nil, err
		}
		if *row == before {
			return nil, errNotWritten
		}
		row.UpdatedAt = time.Now()
		return rows, nil
	})
	if errors.Is(err, errNotWritten) {
		return nil
	}
	return err
}
