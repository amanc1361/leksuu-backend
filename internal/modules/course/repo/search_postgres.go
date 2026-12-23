//go:build pgx

package repo

import "context"

// LibrarySnapshot checks membership and row versions in one MVCC snapshot.
// Unchanged JSONB values stay in TOAST. The lesson/position index supports
// the bucket join. Returning every current key also invalidates deletions.
func (r *PostgresCourseRepo) LibrarySnapshot(ctx context.Context, known []byte, visit func(string, string, string, []byte)) error {
	rows, err := r.pool.Query(ctx, `
 SELECT i.id::text, i.kind, i.xmin::text,
 CASE WHEN ($1::jsonb ->> i.id::text) IS DISTINCT FROM i.xmin::text THEN i.payload END
 FROM courses c JOIN lessons l ON l.course_id=c.id JOIN lesson_items i ON i.lesson_id=l.id
 WHERE c.title='__media_library__' AND i.kind IN ('music','story','video','podcast')`, known)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, kind, version string
		var payload []byte
		if err := rows.Scan(&id, &kind, &version, &payload); err != nil {
			return err
		}
		visit(id, kind, version, payload)
	}
	return rows.Err()
}
