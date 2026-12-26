package storage

// photoMigration is the historical SQLite v17 / PostgreSQL P4 migration.
var photoMigration = []string{
	`ALTER TABLE users ADD COLUMN photo_generation BIGINT NOT NULL DEFAULT 0`,
	`CREATE TABLE photo_heads (
		owner TEXT NOT NULL, library TEXT NOT NULL, first_gen BIGINT NOT NULL, last_gen BIGINT NOT NULL DEFAULT 0,
		commit_id TEXT NOT NULL, root_id TEXT NOT NULL, PRIMARY KEY(owner,library,first_gen),
		FOREIGN KEY(owner,library) REFERENCES libraries(owner_user_id,id) ON DELETE CASCADE
	)`,
	`CREATE UNIQUE INDEX photo_current_head ON photo_heads(owner,library) WHERE last_gen=0`,
	`CREATE INDEX photo_old_heads ON photo_heads(last_gen) WHERE last_gen>0`,
	`CREATE TABLE photo_items (
		owner TEXT NOT NULL, library TEXT NOT NULL, path TEXT NOT NULL, first_gen BIGINT NOT NULL, last_gen BIGINT NOT NULL DEFAULT 0,
		modified TEXT NOT NULL, name_key TEXT NOT NULL, PRIMARY KEY(owner,library,path,first_gen),
		FOREIGN KEY(owner,library) REFERENCES libraries(owner_user_id,id) ON DELETE CASCADE
	)`,
	`CREATE INDEX photo_timeline ON photo_items(owner,modified DESC,library DESC,path DESC)`,
	`CREATE INDEX photo_library_timeline ON photo_items(owner,library,modified DESC,path DESC)`,
	`CREATE INDEX photo_old_items ON photo_items(last_gen) WHERE last_gen>0`,
}
