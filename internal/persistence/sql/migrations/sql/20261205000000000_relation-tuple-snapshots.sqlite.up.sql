ALTER TABLE keto_relation_tuples ADD COLUMN revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE keto_relation_tuples ADD COLUMN deleted_revision INTEGER NULL;

CREATE TABLE keto_relation_tuple_revisions
(
    nid      UUID    NOT NULL PRIMARY KEY,
    revision INTEGER NOT NULL
);

INSERT INTO keto_relation_tuple_revisions (nid, revision)
SELECT id, 0
FROM networks;

CREATE INDEX keto_relation_tuples_snapshot_idx ON keto_relation_tuples (nid, revision, deleted_revision);
