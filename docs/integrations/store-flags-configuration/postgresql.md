# Postgresql

## Overview[​](#overview "Direct link to Overview")

<!-- -->

Load the configuration from Postgresql database. This retriever is useful when you are using Postgresql and want to use a database to store your configuration files.

<!-- -->

## Postgresql Table Format[​](#postgresql-table-format "Direct link to Postgresql Table Format")

If you use Postgresql to store your flags, you need a specific format to store your flags.

**The table should have the following columns:**

* `flag_name`: the name of your feature flag.
* `flagset`: the flag set name. Use `default` for top-level configuration.
* `config`: the configuration of your feature flag in JSON format.

note

You can customize the column names by configuring the retriever options. The example above uses the default column names that works out of the box.

You can also add more columns to the table for your own needs, but only those 3 fields are mandatory to work with the GO Feature Flag retriever.

init\_table.sql

```
-- ----------------------------------------------------------------------------

-- GO FEATURE FLAG POSTGRESQL RETRIEVER INITIALIZATION SCRIPT

-- This script is used to initialize the PostgreSQL database for the Go Feature Flag retriever.

-- This is a very minimal setup for the retriever, you can add more columns or constraints to the table if you need to.

-- ----------------------------------------------------------------------------



-- Enable UUID extension if not already enabled

CREATE EXTENSION IF NOT EXISTS "uuid-ossp";



-- Create the go_feature_flag table

CREATE TABLE IF NOT EXISTS go_feature_flag (

    id UUID PRIMARY KEY DEFAULT uuid_generate_v4(),

    flag_name VARCHAR(255) NOT NULL,

    flagset VARCHAR(255) NOT NULL,

    config JSONB NOT NULL

);



-- Create indexes for better query performance

CREATE INDEX IF NOT EXISTS idx_go_feature_flag_flagset ON go_feature_flag(flagset);

CREATE INDEX IF NOT EXISTS idx_go_feature_flag_flag_name ON go_feature_flag(flag_name);

CREATE INDEX IF NOT EXISTS idx_go_feature_flag_flagset_flag_name ON go_feature_flag(flagset, flag_name);



-- Add a unique constraint to prevent duplicate flags in the same flagset

ALTER TABLE go_feature_flag ADD CONSTRAINT unique_flag_per_flagset UNIQUE (flag_name, flagset);
```

You can use the [init\_table.sql](https://github.com/thomaspoignant/go-feature-flag/blob/main/retriever/postgresqlretriever/testdata/sql/init.sql) file as a reference to create your table.

## Filter on flagset[​](#filter-on-flagset "Direct link to Filter on flagset")

Every query filters on the `flagset` column. A flag set named `team-a` reads only rows where `flagset = 'team-a'`, even if another team uses the same flag key.

| Configuration                                                                                     | Rows returned                              |
| ------------------------------------------------------------------------------------------------- | ------------------------------------------ |
| Relay proxy with a PostgreSQL entry under `flagSets`                                              | Exact match for the required flag set name |
| Go module with an explicit name other than `default` or `""`                                      | Exact match for `ffclient.Config.Name`     |
| Top-level relay proxy retriever, CLI `evaluate`, or Go module with a nil, empty or `default` name | Only `'default'`, `''` and SQL `NULL`      |

For example, this flag set reads only the rows for `team-a`:

goff-proxy.yaml

```
flagSets:

  - name: team-a

    apiKeys:

      - "team-a-api-key"

    retriever:

      kind: postgresql

      uri: "postgres://user:password@localhost:5432/dbname"

      table: go_feature_flag
```

The default query selects the following rows:

```
SELECT flag_name, config FROM go_feature_flag

WHERE flagset = 'default' OR flagset = '' OR flagset IS NULL;
```

Use `'default'` for new rows. The example schema requires a non-null value, but the retriever also supports tables with a nullable `flagset` column. If the same flag key appears more than once, the retriever logs an error and prefers `'default'`, then `''`, then `NULL`. If multiple rows share the highest priority, retrieval fails. Keep one row per flag key in each flag set.

Upgrading an existing deployment

The relay proxy reserves `default` for top-level configuration. Rename any explicit `default` flag set and give every unnamed PostgreSQL flag set a nonblank name. Update the corresponding database rows to match each new name. Check which team owns each row before changing a shared table.

Standalone clients that previously read the entire table now read only default rows. To read a named set, configure its name in the Go module or under `flagSets` in the relay proxy.

If you use `persistentFlagConfigurationFile`, give each affected flag set a fresh, separate cache path before restarting. Start with PostgreSQL available so the proxy can rebuild the cache. An old fallback file may contain flags from other sets.

## Configure the relay proxy[​](#configure-the-relay-proxy "Direct link to Configure the relay proxy")

To configure your relay proxy to use the <!-- -->Postgresql<!-- --> retriever, you need to add the following configuration to your relay proxy configuration file:

goff-proxy.yaml

```
# ...

retrievers:

  - kind: postgresql

    uri: "postgres://user:password@localhost:5432/dbname"

    table: "go_feature_flag"

# ...
```

| Field name | Mandatory | Type   | Default  | Description                                                                                                         |
| ---------- | --------- | ------ | -------- | ------------------------------------------------------------------------------------------------------------------- |
| `kind`     | **        | string | **none** | **Value should be `postgresql`**.<br />*This field is mandatory and describes which retriever you are using.*       |
| `uri`      | **        | string | **none** | Connection URI of your postgres instance.                                                                           |
| `table`    | **        | string | **none** | Name of the table where your flags are stored.                                                                      |
| `columns`  | **        | object | **none** | Custom column name mapping. See [How to use custom column names](#how-to-use-custom-column-names) for more details. |

### How to use custom column names[​](#how-to-use-custom-column-names "Direct link to How to use custom column names")

You can use custom column names by configuring the `columns` field.

goff-proxy.yaml

```
# ...

retrievers:

  - kind: postgresql

    uri: "postgres://user:password@localhost:5432/dbname"

    table: "go_feature_flag"

    columns:

      flag_name: "name"

      flagset: "namespace"

      config: "settings"
```

The `columns` field, is a map of the default column names to the custom column names in your postgres table.

## Configure the GO Module[​](#configure-the-go-module "Direct link to Configure the GO Module")

To configure your GO module to use the <!-- -->Postgresql<!-- --> retriever, you need to add the following configuration to your `ffclient.Config{}` object:

example.go

```
err := ffclient.Init(ffclient.Config{

    PollingInterval: 3 * time.Second,

	  Retriever: &postgresqlretriever.Retriever{

      URI: "postgres://user:password@localhost:5432/dbname",

      Table: "go_feature_flag",

      Columns: map[string]string{

        "flag_name": "name",

        "flagset": "namespace",

        "config": "settings",

      },

    },

})

defer ffclient.Close()
```

| Field     | Mandatory | Description                                                                                                         |
| --------- | --------- | ------------------------------------------------------------------------------------------------------------------- |
| `uri`     | **        | Connection URI of your postgres instance.                                                                           |
| `table`   | **        | Name of the table where your flags are stored.                                                                      |
| `columns` | **        | Custom column name mapping. See [How to use custom column names](#how-to-use-custom-column-names) for more details. |
