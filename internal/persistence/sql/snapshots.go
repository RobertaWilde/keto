// Copyright © 2026 Ory Corp
// SPDX-License-Identifier: Apache-2.0

package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/gofrs/uuid"
	"github.com/ory/x/sqlcon"

	"github.com/ory/keto/internal/relationtuple"
)

const relationTupleRevisionsTableName = "keto_relation_tuple_revisions"

type relationTupleRevision struct {
	Revision int64 `db:"revision"`
}

func (p *Persister) currentSnapshotRevision(ctx context.Context) (int64, bool, error) {
	var row relationTupleRevision
	err := p.Connection(ctx).
		RawQuery(fmt.Sprintf("SELECT revision FROM %s WHERE nid = ?", relationTupleRevisionsTableName), p.NetworkID(ctx)).
		First(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, true, nil
	}
	if err != nil {
		handled := sqlcon.HandleError(err)
		if errors.Is(handled, sqlcon.ErrNoSuchTable()) || errors.Is(handled, sqlcon.ErrNoSuchColumn()) {
			// Migration tests exercise the persister against historical schemas.
			return 0, false, nil
		}
		return 0, false, handled
	}
	return row.Revision, true, nil
}

// nextSnapshotRevision returns a monotonically increasing revision for the
// current network. Callers must invoke it inside the write transaction. The
// revision row is locked so that commits are ordered consistently with the
// revisions assigned to them.
func (p *Persister) nextSnapshotRevision(ctx context.Context) (int64, error) {
	conn := p.Connection(ctx)
	nid := p.NetworkID(ctx)

	var insert string
	if conn.Dialect.Name() == "mysql" {
		insert = fmt.Sprintf("INSERT IGNORE INTO %s (nid, revision) VALUES (?, 0)", relationTupleRevisionsTableName)
	} else {
		insert = fmt.Sprintf("INSERT INTO %s (nid, revision) VALUES (?, 0) ON CONFLICT (nid) DO NOTHING", relationTupleRevisionsTableName)
	}
	if err := conn.RawQuery(insert, nid).Exec(); err != nil {
		return 0, sqlcon.HandleError(err)
	}

	var row relationTupleRevision
	query := fmt.Sprintf("SELECT revision FROM %s WHERE nid = ?", relationTupleRevisionsTableName)
	switch conn.Dialect.Name() {
	case "cockroach", "mysql", "postgres", "yugabyte":
		query += " FOR UPDATE"
	}
	if err := conn.RawQuery(query, nid).First(&row); err != nil {
		return 0, sqlcon.HandleError(err)
	}

	next := row.Revision + 1
	if err := conn.
		RawQuery(fmt.Sprintf("UPDATE %s SET revision = ? WHERE nid = ?", relationTupleRevisionsTableName), next, nid).
		Exec(); err != nil {
		return 0, sqlcon.HandleError(err)
	}
	return next, nil
}

func (p *Persister) buildDeleteAll(nid uuid.UUID, revision int64, query *relationtuple.RelationQuery) (string, []any, error) {
	if query == nil {
		query = &relationtuple.RelationQuery{}
	}

	clauses := []string{"nid = ?", "deleted_revision IS NULL"}
	args := []any{nid}
	if query.Namespace != nil {
		clauses = append(clauses, "namespace = ?")
		args = append(args, *query.Namespace)
	}
	if query.Object != nil {
		clauses = append(clauses, "object = ?")
		args = append(args, *query.Object)
	}
	if query.Relation != nil {
		clauses = append(clauses, "relation = ?")
		args = append(args, *query.Relation)
	}
	if query.Subject != nil {
		subjectClause, subjectArgs, err := whereSubject(query.Subject)
		if err != nil {
			return "", nil, err
		}
		clauses = append(clauses, subjectClause)
		args = append(args, subjectArgs...)
	}

	statement := fmt.Sprintf(
		"UPDATE %s SET deleted_revision = ? WHERE %s",
		(&RelationTuple{}).TableName(),
		strings.Join(clauses, " AND "),
	)
	return statement, append([]any{revision}, args...), nil
}
