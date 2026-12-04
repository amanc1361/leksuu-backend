DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM course_deletions) THEN
  RAISE EXCEPTION 'Finish pending course file cleanup before reverting this migration';
 END IF;
END $$;
DROP TABLE course_deletions;
