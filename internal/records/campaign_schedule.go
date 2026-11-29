package records

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type CampaignScheduleInput struct {
	Expected   uint64    `json:"campaign_rev"`
	CloseAfter time.Time `json:"close_compatibility_after"`
}

type CampaignWaveProgress struct {
	Repository string `json:"repository_id"`
	State      string `json:"state"`
}

func (s *Store) ScheduleMigrationCampaign(ctx context.Context, i Identity, key, id string, in CampaignScheduleInput) (MigrationCampaign, error) {
	if in.CloseAfter.IsZero() || in.CloseAfter.UTC().Year() > 9999 {
		return MigrationCampaign{}, ErrInvalid
	}
	in.CloseAfter = in.CloseAfter.UTC()
	request := struct {
		ID string
		CampaignScheduleInput
	}{id, in}
	return mutate(ctx, s, i, key, "schedule-migration-campaign", request, []string{"maintainer"}, func(tx *sql.Tx, _ Workspace) (MigrationCampaign, error) {
		campaign, err := readCampaign(ctx, tx, i, id)
		if err != nil {
			return campaign, err
		}
		if campaign.Revision != in.Expected || campaign.State == "delivered" ||
			(campaign.Strategy != "dual-version" && campaign.Strategy != "expand-contract") {
			return campaign, ErrConflict
		}
		if err := checkCampaignPolicies(ctx, tx, i, campaign); err != nil {
			return campaign, err
		}
		previous := campaign.CloseAfter
		campaign.CloseAfter = &in.CloseAfter
		campaign.Revision++
		return campaign, saveCampaign(ctx, tx, i, campaign, "schedule-migration-campaign", map[string]any{
			"revision": campaign.Revision, "previous_close_compatibility_after": previous, "close_compatibility_after": in.CloseAfter,
		})
	}, func(tx *sql.Tx, previous MigrationCampaign) error {
		return checkCampaignPolicies(ctx, tx, i, previous)
	})
}

func campaignWaveProgress(ctx context.Context, db *sql.Tx, i Identity, c MigrationCampaign) (map[string][]CampaignWaveProgress, error) {
	if len(c.Waves) == 0 {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT wave_id,repository FROM campaign_bundles
		WHERE tenant=? AND workspace=? AND campaign=? AND adoption_ref IS NOT NULL`, i.Tenant, i.Workspace, c.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	adopted := make(map[[2]string]bool)
	for rows.Next() {
		var item [2]string
		if err := rows.Scan(&item[0], &item[1]); err != nil {
			return nil, err
		}
		adopted[item] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make(map[string][]CampaignWaveProgress, len(c.Waves))
	for index, wave := range c.Waves {
		for _, change := range wave.Changes {
			state := "awaiting_adoption"
			switch {
			case adopted[[2]string{wave.ID, change.Repository}]:
				state = "adopted"
			case index > c.ActiveWave:
				state = "waiting_for_wave"
			case index == c.ActiveWave:
				repo, err := estateRepository(ctx, db, i, change.Repository)
				if err != nil {
					return nil, err
				}
				if repo.Snapshot != change.Base {
					state = "baseline_drifted"
				}
			}
			out[wave.ID] = append(out[wave.ID], CampaignWaveProgress{Repository: change.Repository, State: state})
		}
	}
	return out, nil
}

func checkCompatibilityWindow(ctx context.Context, tx *sql.Tx, c MigrationCampaign, wave string) error {
	if wave != "W3" || c.CloseAfter == nil {
		return nil
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT UTC_TIMESTAMP(6)").Scan(&now); err != nil {
		return err
	}
	if now.Before(*c.CloseAfter) {
		return fmt.Errorf("%w: compatibility removal can be adopted from %s", ErrConflict, c.CloseAfter.Format(time.RFC3339))
	}
	return nil
}
