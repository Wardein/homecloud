package dashboard

import (
	"context"
	"database/sql"
)

// Add legt ein Widget am ersten freien Platz an. Von Arten, die nur einmal
// sinnvoll sind, wird stattdessen das vorhandene wieder eingeblendet.
func (d *Dashboard) Add(ctx context.Context, userID int64, widget Widget) (Instance, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return Instance{}, err
	}
	defer tx.Rollback()
	if _, ok := widget.(Repeatable); !ok {
		existing, err := listInstances(ctx, tx, userID)
		if err != nil {
			return Instance{}, err
		}
		for _, inst := range existing {
			if inst.Type == widget.Type() {
				if inst, err = show(ctx, tx, inst, existing); err != nil {
					return Instance{}, err
				}
				return inst, tx.Commit()
			}
		}
	}
	inst, err := addInstance(ctx, tx, userID, widget)
	if err != nil {
		return Instance{}, err
	}
	return inst, tx.Commit()
}

// Show blendet ein Widget wieder ein, möglichst am alten Platz. Gibt es die
// Instanz nicht oder gehört sie jemand anderem, kommt sql.ErrNoRows.
func (d *Dashboard) Show(ctx context.Context, userID, id int64) (Instance, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return Instance{}, err
	}
	defer tx.Rollback()
	existing, err := listInstances(ctx, tx, userID)
	if err != nil {
		return Instance{}, err
	}
	for _, inst := range existing {
		if inst.ID == id {
			if inst, err = show(ctx, tx, inst, existing); err != nil {
				return Instance{}, err
			}
			return inst, tx.Commit()
		}
	}
	return Instance{}, sql.ErrNoRows
}

func show(ctx context.Context, tx *sql.Tx, inst Instance, existing []Instance) (Instance, error) {
	if !inst.Hidden {
		return inst, nil
	}
	if !isFree(existing, inst.X, inst.Y, inst.W, inst.H) {
		inst.X, inst.Y = freeSpot(existing, inst.W, inst.H)
	}
	inst.Hidden = false
	_, err := tx.ExecContext(ctx, "UPDATE widget_instances SET hidden = 0, x = ?, y = ? WHERE id = ?",
		inst.X, inst.Y, inst.ID)
	return inst, err
}

// Hide nimmt ein Widget von der Seite. Inhalt, Einstellungen, Größe und Platz
// bleiben gespeichert.
func (d *Dashboard) Hide(ctx context.Context, userID, id int64) error {
	return d.change(ctx, "UPDATE widget_instances SET hidden = 1 WHERE id = ? AND user_id = ?", id, userID)
}

// Delete löscht ein Widget endgültig. Seine Inhalte räumt die Datenbank über
// ON DELETE CASCADE mit ab.
func (d *Dashboard) Delete(ctx context.Context, userID, id int64) error {
	return d.change(ctx, "DELETE FROM widget_instances WHERE id = ? AND user_id = ?", id, userID)
}

func (d *Dashboard) change(ctx context.Context, query string, args ...any) error {
	res, err := d.db.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}
