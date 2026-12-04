-- No FK: the cleanup manifest must survive removal of the course tree.
CREATE TABLE course_deletions (
 course_id uuid PRIMARY KEY,
 title text NOT NULL,
 keys text[] NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now()
);
