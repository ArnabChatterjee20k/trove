package store

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestTreesAreReadByFolder(t *testing.T) {
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "trove.db"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for _, query := range []string{removeTree, "SELECT id FROM files " + whereInTree} {
		rows, err := s.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, "a", "b")
		if err != nil {
			t.Fatal(err)
		}
		var plan strings.Builder
		for rows.Next() {
			var id, parent, unused int
			var step string
			if err := rows.Scan(&id, &parent, &unused, &step); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(step + "\n")
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
		// Every step over files must also know the folder or the file.
		for step := range strings.Lines(plan.String()) {
			if strings.Contains(step, " files") && !strings.Contains(step, "parent_id=?") && !strings.Contains(step, " id=?") && !strings.Contains(step, "AND id=?") {
				t.Errorf("reads the whole list:\n%s", plan.String())
				break
			}
		}
	}
}
