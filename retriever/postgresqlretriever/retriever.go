package postgresqlretriever

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/thomaspoignant/go-feature-flag/retriever"
	"github.com/thomaspoignant/go-feature-flag/utils"
	"github.com/thomaspoignant/go-feature-flag/utils/fflog"
)

var defaultColumns = map[string]string{
	"flag_name": "flag_name",
	"flagset":   "flagset",
	"config":    "config",
}

type Retriever struct {
	URI     string
	Table   string
	Columns map[string]string

	logger  *fflog.FFLogger
	status  retriever.Status
	columns map[string]string
	pool    *pgxpool.Pool
	flagset *string
}

func (r *Retriever) Init(ctx context.Context, logger *fflog.FFLogger, flagset *string) error {
	r.status = retriever.RetrieverNotReady
	r.logger = logger
	if r.logger == nil {
		r.logger = &fflog.FFLogger{}
	}

	r.columns = r.getColumnNames()
	r.flagset = flagset

	if r.pool == nil {
		r.logger.Info("Initializing PostgreSQL retriever")
		r.logger.Debug("Using columns", "columns", r.columns)

		pool, err := GetPool(ctx, r.URI)
		if err != nil {
			r.status = retriever.RetrieverError
			return err
		}

		r.pool = pool
	}

	r.status = retriever.RetrieverReady
	return nil
}

// Status returns the current status of the retriever
func (r *Retriever) Status() retriever.Status {
	if r == nil || r.status == "" {
		return retriever.RetrieverNotReady
	}
	return r.status
}

// Shutdown closes the database connection.
func (r *Retriever) Shutdown(ctx context.Context) error {
	if r.pool != nil {
		ReleasePool(ctx, r.URI)
		r.pool = nil
	}
	return nil
}

// Retrieve fetches flag configuration from PostgreSQL.
func (r *Retriever) Retrieve(ctx context.Context) ([]byte, error) {
	if r.pool == nil {
		return nil, fmt.Errorf("database connection pool is not initialized")
	}

	query, scope := r.buildQuery()
	r.logger.Debug("Executing PostgreSQL query", "query", query, "flagset", scope)
	rows, err := r.pool.Query(ctx, query, scope)
	if err != nil {
		return nil, fmt.Errorf("failed to execute query: %w", err)
	}
	defer rows.Close()

	// Map to store flag configurations with flag_name as key
	flagConfigs := make(map[string]any)

	// Rows for each key are ordered by priority. Keep the first and reject ambiguous winners.
	var tracker duplicateTracker
	for rows.Next() {
		var flagName string
		var configData []byte
		var source pgtype.Text

		if err := rows.Scan(&flagName, &configData, &source); err != nil {
			r.logger.Error("Failed to scan row", "error", err)
			continue
		}

		skip, err := tracker.check(r.logger, flagName, source)
		if err != nil {
			return nil, err
		}
		if skip {
			continue
		}

		// Parse the JSON config data into a map
		var config map[string]any
		if err := json.Unmarshal(configData, &config); err != nil {
			r.logger.Error("Failed to unmarshal config data", "error", err, "flagName", flagName)
			continue
		}
		flagConfigs[flagName] = config
	}

	// Check for any errors that occurred during row iteration
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows iteration error: %w", err)
	}

	// If no flags found, return empty JSON object
	if len(flagConfigs) == 0 {
		return []byte("{}"), nil
	}

	// Marshal the flag configurations to JSON
	result, err := json.Marshal(flagConfigs)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal flag configurations: %w", err)
	}

	r.logger.Debug("Retrieved flags from PostgreSQL", "count", len(flagConfigs))
	return result, nil
}

// OutputFormat declares that this retriever always returns JSON-encoded data,
// so the manager can pick the JSON parser regardless of the global FileFormat.
func (r *Retriever) OutputFormat() string {
	return "json"
}

// duplicateTracker detects flags returned several times by the query.
type duplicateTracker struct {
	winner          pgtype.Text
	lastName        string
	haveWinner      bool
	loggedDuplicate bool
}

// check records the row and reports whether it must be skipped because a
// higher-priority row for the same flag was already kept. It returns an error
// when the kept row and this one have the same priority (ambiguous winner).
func (d *duplicateTracker) check(logger *fflog.FFLogger, flagName string, source pgtype.Text) (bool, error) {
	if !d.haveWinner || d.lastName != flagName {
		d.lastName, d.winner = flagName, source
		d.haveWinner, d.loggedDuplicate = true, false
		return false, nil
	}
	if source == d.winner {
		err := fmt.Errorf("duplicate flag %q has multiple highest-priority rows in flagset %q",
			flagName, flagsetLabel(d.winner))
		logger.Error(err.Error())
		return false, err
	}
	if !d.loggedDuplicate {
		logger.Error("duplicate flag in default scope, using highest priority row",
			"flagName", flagName, "selectedFlagset", flagsetLabel(d.winner))
		d.loggedDuplicate = true
	}
	return true, nil
}

func flagsetLabel(source pgtype.Text) string {
	switch {
	case !source.Valid:
		return "NULL"
	case source.String == "":
		return "empty"
	default:
		return source.String
	}
}

// buildQuery always scopes the query, even for standalone clients.
func (r *Retriever) buildQuery() (string, string) {
	flagNameCol := pgx.Identifier{r.columns["flag_name"]}.Sanitize()
	configCol := pgx.Identifier{r.columns["config"]}.Sanitize()
	tableCol := pgx.Identifier{r.Table}.Sanitize()
	flagsetCol := pgx.Identifier{r.columns["flagset"]}.Sanitize()

	query := fmt.Sprintf("SELECT %s, %s, %s FROM %s WHERE %s = $1",
		flagNameCol, configCol, flagsetCol, tableCol, flagsetCol)
	if r.flagset != nil && *r.flagset != "" && *r.flagset != utils.DefaultFlagSetName {
		return query + " ORDER BY " + flagNameCol, *r.flagset
	}

	// Equality with $1 sorts true (default), false (empty), then NULL.
	query += fmt.Sprintf(" OR %s = '' OR %s IS NULL ORDER BY %s, (%s = $1) DESC NULLS LAST",
		flagsetCol, flagsetCol, flagNameCol, flagsetCol)
	return query, utils.DefaultFlagSetName
}

// getColumnNames returns the column names to use for database queries.
// If r.Columns is provided, it merges those values with defaultColumns,
// using defaults for any missing entries.
func (r *Retriever) getColumnNames() map[string]string {
	// Start with a copy of defaultColumns
	columns := make(map[string]string)
	for k, v := range defaultColumns {
		columns[k] = v
	}

	// Override with any provided custom columns
	if r.Columns != nil {
		for k, v := range r.Columns {
			columns[k] = v
		}
	}

	return columns
}
