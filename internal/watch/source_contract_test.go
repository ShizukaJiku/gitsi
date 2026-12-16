package watch

import (
	"reflect"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

func TestFSSourceOutboxListsMailboxMetadataOnly(t *testing.T) {
	store := &mailbox.Store{Root: t.TempDir()}
	item, err := store.Add(mailbox.Outbox, mailbox.File, "report.zip", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := (&FSSource{Mailbox: store}).Outbox()
	if err != nil || len(got) != 1 {
		t.Fatalf("Outbox = %+v, %v", got, err)
	}
	if !reflect.DeepEqual(got[0], OutboxItem{ID: item.ID, Kind: string(item.Kind), Name: item.Name, Size: item.Size}) {
		t.Fatalf("Outbox metadata = %+v", got[0])
	}
}
