package main

import (
	"sync"
	"testing"

	"github.com/amgazal/relay-queue/internal/application"
	"github.com/amgazal/relay-queue/internal/testdb"
)

func TestPolicyPatches(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	var wg sync.WaitGroup
	for flag, value := range map[string]string{"--queues": "mail,sms", "--priority": "0", "--concurrency": "2", "--budget": "5"} {
		wg.Go(func() {
			if _, err := policy(ctx, db, []string{application.Legacy, flag, value}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	var ok bool
	err := db.QueryRow(ctx, `SELECT max_concurrent=2 AND allowed_queues='{mail,sms}' AND max_priority=0 AND
 submissions_per_minute=5 AND (SELECT count(*) FROM management_events)=4 FROM applications`).Scan(&ok)
	if err != nil || !ok {
		t.Fatal(err, ok)
	}
	for flag, value := range map[string]string{"--queues": "mail,*", "--priority": "1001", "--concurrency": "-1"} {
		if _, err := policy(ctx, db, []string{application.Legacy, flag, value}); err == nil {
			t.Fatal(flag)
		}
	}
}
