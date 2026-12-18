package sqlbackup

import (
	"context"
	"errors"
	"os/exec"
	"regexp"
	"sovrel.local/sovrel/internal/model"
	"strings"
)

// CatalogTables uses only local clients and constant catalog queries. Never
// accept a connection string, host or query from a management request.
func CatalogTables(ctx context.Context, engine, database string) ([]string, error) {
	safe := regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]{0,62}$")
	if !safe.MatchString(database) {
		return nil, errors.New("invalid database")
	}
	tool := engine
	var args []string
	switch engine {
	case "postgresql":
		tool = "psql"
		args = []string{"-X", "--no-password", "--dbname=" + database, "-At", "--command=SELECT tablename FROM pg_catalog.pg_tables WHERE schemaname='public' ORDER BY tablename"}
	case "mysql", "mariadb":
		args = []string{"--no-defaults"}
		if engine == "mysql" {
			args = append(args, "--no-login-paths")
		}
		args = append(args, "--protocol=socket", "--host=localhost", "--batch", "--skip-column-names", "--database="+database, "--execute=SELECT TABLE_NAME FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_TYPE='BASE TABLE' ORDER BY TABLE_NAME")
	default:
		return nil, errors.New("invalid engine")
	}
	bin, err := trustedSQLExecutable(tool)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	if engine == "postgresql" {
		cmd.Env = pgEnvironment(model.Database{})
	}
	data, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var tables []string
	for _, s := range strings.Split(string(data), "\n") {
		s = strings.TrimSuffix(s, "\r")
		if safe.MatchString(s) {
			tables = append(tables, s)
		}
	}
	return tables, nil
}
