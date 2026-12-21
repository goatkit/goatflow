-- Process ticket templates storing pre-filled ticket payloads linked to a workflow process.
CREATE TABLE IF NOT EXISTS pm_process_template (
    id INT NOT NULL AUTO_INCREMENT,
    entity_id VARCHAR(50) NOT NULL,
    process_entity_id VARCHAR(50) NOT NULL,
    name VARCHAR(200) NOT NULL,
    description VARCHAR(500) NOT NULL DEFAULT '',
    config LONGBLOB NOT NULL,
    valid_id SMALLINT NOT NULL DEFAULT 1,
    create_time DATETIME NOT NULL,
    create_by INT NOT NULL,
    change_time DATETIME NOT NULL,
    change_by INT NOT NULL,
    PRIMARY KEY (id),
    UNIQUE KEY pm_process_template_entity_id (entity_id),
    KEY pm_process_template_process_entity_id (process_entity_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
