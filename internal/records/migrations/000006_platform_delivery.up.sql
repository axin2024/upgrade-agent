CREATE TABLE campaign_platform_bindings (
    tenant VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    workspace VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    repository CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    payload JSON NOT NULL,
    PRIMARY KEY (tenant, workspace, repository),
    FOREIGN KEY (tenant, workspace, repository) REFERENCES estate_repositories(tenant, workspace, id)
) ENGINE=InnoDB;

CREATE TABLE campaign_platform_deliveries (
    tenant VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    workspace VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    campaign CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    bundle CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    payload JSON NOT NULL,
    PRIMARY KEY (tenant, workspace, campaign, bundle),
    FOREIGN KEY (tenant, workspace, campaign, bundle) REFERENCES campaign_bundles(tenant, workspace, campaign, id)
) ENGINE=InnoDB;
