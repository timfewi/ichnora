# Restore compatibility fixture

`backup-0.5.0.db.gz.base64` is a synthetic backup created by the 0.5.0
source at `a57a959da9055226adf2383c5af552de32db77b0`, using its locked
SQLite 3.54.0. It contains only the invented records in the generator. Keep
these bytes frozen so tests exercise the old database and FTS definitions,
not a schema regenerated with today's SQLite.

To reproduce, copy `backup_0_5_0_test.go` to `internal/store/` in a scratch
checkout at that commit. From that checkout run:

```sh
export ICHNORA_FIXTURE_OUTPUT=/absolute/scratch/path/backup.db
nix develop . -c go test -tags libsqlite3 -count=1 -v ./internal/store -run '^TestGenerateCompatibilityBackup$'
gzip -n -9 -c "$ICHNORA_FIXTURE_OUTPUT" | base64 -w76 > backup-0.5.0.db.gz.base64
```

The uncompressed database SHA-256 is
`8a332ced253eeeff630b1c865b84b1dc6fdaaa1edec0c56609354f9574280f98`.
