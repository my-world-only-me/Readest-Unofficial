package store

// VocabularyRow is one stored word of the vocabulary builder.
//
// The searchable columns (id, updated_at) are duplicated out of `Data` because
// the pull is a keyset over them; everything else lives in Data so the row shape
// can evolve with the client without a migration.
type VocabularyRow struct {
	UserID  string
	ID      string
	Lang    string
	WordKey string
	Word    string
	State   string
	Hint    *string
	// Occurrences is the raw JSON array of {sentence, at}.
	Occurrences []byte
	CreatedAt   int64
	ModifiedAt  int64
	DeletedAt   *int64
	// UpdatedAt is server-stamped on every write and is the pull cursor.
	UpdatedAt string
	// Data is the row as returned to the client (DB-shaped JSON).
	Data []byte
}
