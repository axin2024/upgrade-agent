CREATE TABLE database_contracts (
    tenant VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    workspace VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    id CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    payload JSON NOT NULL,
    PRIMARY KEY (tenant,workspace,id),
    UNIQUE KEY contract_local_table (id),
    FOREIGN KEY (tenant,workspace) REFERENCES workspaces(tenant,name)
) ENGINE=InnoDB;

CREATE TABLE database_contract_backups (
    tenant VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    workspace VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    contract_id CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    row_id BIGINT UNSIGNED NOT NULL,
    original_value VARCHAR(255),
    PRIMARY KEY (tenant,workspace,contract_id,row_id),
    FOREIGN KEY (tenant,workspace,contract_id) REFERENCES database_contracts(tenant,workspace,id)
) ENGINE=InnoDB;
