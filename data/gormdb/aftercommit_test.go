package gormdb_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestAfterCommitRunsAfterTheOutermostCommitOnly(t *testing.T) {
	db, orm, _ := start(t)
	ctx := context.Background()
	var seen []string
	err := orm.Tx(ctx, func(ctx context.Context) error {
		if err := orm.Conn(ctx).Model(&Account{}).Where("id = 1").Update("balance", 50).Error; err != nil {
			return err
		}
		orm.AfterCommit(ctx, func(ctx context.Context) {
			if orm.InTx(ctx) {
				t.Error("AfterCommit runs with the context of the transaction")
			}
			var balance int
			if err := db.Pool().QueryRow(ctx, "SELECT balance FROM accounts WHERE id = 1").Scan(&balance); err != nil {
				t.Error(err)
			}
			seen = append(seen, fmt.Sprintf("first %d", balance))
		})
		return orm.Tx(ctx, func(ctx context.Context) error {
			orm.AfterCommit(ctx, func(context.Context) { seen = append(seen, "nested") })
			return nil
		})
	})
	if err != nil || strings.Join(seen, ",") != "first 50,nested" {
		t.Fatalf("after the commit: %q, %v; want the functions in order, seeing the change", seen, err)
	}

	seen = nil
	_ = orm.Tx(ctx, func(ctx context.Context) error {
		orm.AfterCommit(ctx, func(context.Context) { seen = append(seen, "rolled back") })
		return errors.New("no")
	})
	orm.AfterCommit(ctx, func(context.Context) { seen = append(seen, "now") })
	if strings.Join(seen, ",") != "now" {
		t.Fatalf("after a rollback and outside a transaction: %q", seen)
	}
}

// What writes through the data module on behalf of the caller — the outbox
// of events — acts after the commit of a GORM transaction too:
// data.DB.AfterCommit sees it.
func TestTheAfterCommitOfTheDataModuleSeesAGORMTransaction(t *testing.T) {
	db, orm, _ := start(t)
	ctx := context.Background()
	var seen []string
	err := orm.Tx(ctx, func(ctx context.Context) error {
		db.AfterCommit(ctx, func(context.Context) { seen = append(seen, "data") })
		orm.AfterCommit(ctx, func(context.Context) { seen = append(seen, "gorm") })
		if len(seen) != 0 {
			t.Errorf("ran inside the transaction: %q", seen)
		}
		return nil
	})
	if err != nil || strings.Join(seen, ",") != "data,gorm" {
		t.Fatalf("after the commit: %q, %v", seen, err)
	}
	seen = nil
	_ = orm.Tx(ctx, func(ctx context.Context) error {
		db.AfterCommit(ctx, func(context.Context) { seen = append(seen, "rolled back") })
		return errors.New("no")
	})
	if len(seen) != 0 {
		t.Fatalf("after a rollback: %q", seen)
	}
}
