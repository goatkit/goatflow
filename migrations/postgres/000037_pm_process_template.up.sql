-- Process ticket templates storing pre-filled ticket payloads linked to a workflow process.
CREATE TABLE IF NOT EXISTS pm_process_template (
    id SERIAL PRIMARY KEY,
    entity_id VARCHAR(50) NOT NULL,
    process_entity_id VARCHAR(50) NOT NULL,
    name VARCHAR(200) NOT NULL,
    description VARCHAR(500) NOT NULL DEFAULT '',
    config BYTEA NOT NULL,
    valid_id SMALLINT NOT NULL DEFAULT 1,
    create_time TIMESTAMP NOT NULL,
    create_by INTEGER NOT NULL,
    change_time TIMESTAMP NOT NULL,
    change_by INTEGER NOT NULL,
    UNIQUE (entity_id)
);

CREATE INDEX IF NOT EXISTS pm_process_template_process_entity_id ON pm_process_template (process_entity_id);
