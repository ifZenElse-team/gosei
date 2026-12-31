module github.com/ifzenelse-team/gosei/data/gormdb

go 1.27.0

require (
	github.com/google/uuid v1.6.0
	github.com/ifzenelse-team/gosei v0.10.0
	github.com/ifzenelse-team/gosei/data v0.10.0
	github.com/jackc/pgx/v5 v5.13.0
	gorm.io/driver/postgres v1.6.3
	gorm.io/gorm v1.31.2
)

require (
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	github.com/jinzhu/inflection v1.0.0 // indirect
	github.com/jinzhu/now v1.1.5 // indirect
	github.com/mfridman/interpolate v0.2.0 // indirect
	github.com/pressly/goose/v3 v3.30.2 // indirect
	go.uber.org/multierr v1.11.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.44.0 // indirect
)

// Inside the repository the other modules are always the current code; the
// directive is ignored by modules that depend on this one.
replace (
	github.com/ifzenelse-team/gosei => ../../
	github.com/ifzenelse-team/gosei/data => ../
)
