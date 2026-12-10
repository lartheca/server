CREATE TABLE server_appearance (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    revision BIGINT NOT NULL CHECK (revision >= 0),
    document TEXT NOT NULL
);
INSERT INTO server_appearance (id, revision, document)
VALUES (1, 0, '{"schema_version":1,"revision":0,"name":"Lartheca"}');
