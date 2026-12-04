DROP INDEX IF EXISTS keto_relation_tuples_snapshot_idx;
DROP TABLE IF EXISTS keto_relation_tuple_revisions;
DELETE FROM keto_relation_tuples WHERE deleted_revision IS NOT NULL;
ALTER TABLE keto_relation_tuples DROP COLUMN deleted_revision;
ALTER TABLE keto_relation_tuples DROP COLUMN revision;
