module github.com/KingresDB/Kingres/kingres/control-plane

go 1.27.4

require (
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	golang.org/x/sync v0.22.0 // indirect
)

require (
	github.com/KingresDB/Kingres/kingres/verifier v0.0.0
	github.com/jackc/pgx/v5 v5.13.0
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3
	go.yaml.in/yaml/v3 v3.0.6
	golang.org/x/sys v0.44.0
	golang.org/x/term v0.38.0
	golang.org/x/text v0.41.0
)

// The verifier module is in the same repository; only its public package witness is used (the formats of the cosignatures of a witness are read by one
// piece of code in kingresd, kingres-witness and kingres-verify).
replace github.com/KingresDB/Kingres/kingres/verifier => ../verifier
