-- DBA only. Run after the workspace and translation-memory SQL files.
-- Run without a surrounding transaction: concurrent index builds permit writes.
-- Index the referencing side of foreign keys to avoid a full scan for every
-- deleted segment/task; the existing partial active-task index is insufficient
-- for cascading deletion of completed and failed tasks.
CREATE INDEX CONCURRENTLY IF NOT EXISTS admin_segments_memory_source
 ON localization_admin.segments(memory_source_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS admin_tasks_segment
 ON localization_admin.tasks(segment_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS admin_tasks_depends_on
 ON localization_admin.tasks(depends_on);
CREATE INDEX CONCURRENTLY IF NOT EXISTS localization_jobs_lesson
 ON localization.jobs(lesson_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS localization_drafts_job
 ON localization.drafts(job_id);
