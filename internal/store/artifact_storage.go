package store

import "context"

// RegisteredArtifactNames returns the generated filenames still referenced by
// PostgreSQL. Artifact storage names are always the metadata UUID, never a
// caller-provided path.
func (s *Store) RegisteredArtifactNames(ctx context.Context) (map[string]struct{}, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id::text FROM execution_artifacts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := make(map[string]struct{})
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names[name] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return names, nil
}
