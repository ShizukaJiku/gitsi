package drop

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// newest returns the most recent item.
func newest(items []mailbox.Item) mailbox.Item {
	n := items[0]
	for _, it := range items[1:] {
		if it.Created.After(n.Created) {
			n = it
		}
	}
	return n
}

// number is the item's number as -list shows it: the one the hub gave it, which does not change while it lives. An item from a
// hub without numbers has its position.
func number(items []mailbox.Item, i int) int {
	if items[i].N > 0 {
		return items[i].N
	}
	return i + 1
}

// pick resolves each argument as an item number ("2", the one -list shows) or as an id (or a unique id prefix). A number never
// reaches another item when the list changed since it was shown: a taken or discarded item's number is not given again. Digits
// that are no item's number are tried as an id only from 4 characters on, so an old short number does not pick an id by chance.
func pick(items []mailbox.Item, ids []string) ([]mailbox.Item, error) {
	var out []mailbox.Item
	for _, id := range ids {
		// -list never shows a sign or a leading zero: with one, it is not a number.
		if n, err := strconv.Atoi(id); err == nil && id[0] >= '1' && id[0] <= '9' {
			i := 0
			for i < len(items) && number(items, i) != n {
				i++
			}
			if i < len(items) {
				out = append(out, items[i])
				continue
			}
			if len(id) < 4 {
				return nil, fmt.Errorf("there is no item number %d in the mailbox: it was taken or discarded, or never existed (see gitsi take -list)", n)
			}
		}
		var hit []mailbox.Item
		for _, it := range items {
			if len(id) > 0 && len(id) <= len(it.ID) && it.ID[:len(id)] == id {
				hit = append(hit, it)
			}
		}
		switch len(hit) {
		case 0:
			return nil, fmt.Errorf("there is no item with number or id %q in the mailbox (see gitsi take -list)", id)
		case 1:
			out = append(out, hit[0])
		default:
			return nil, errors.New("the id " + id + " is ambiguous; use more characters")
		}
	}
	return out, nil
}

func printItems(env *module.Env, items []mailbox.Item) {
	if env.JSON {
		if items == nil {
			items = []mailbox.Item{}
		}
		_ = env.PrintJSON(items)
		return
	}
	if len(items) == 0 {
		fmt.Fprintln(env.Stdout, "(empty)")
		return
	}
	for i, it := range items {
		from := ""
		if it.From != "" { // sent by an edge through the shared mailbox; without it, the hub left it
			from = "  from " + it.From
		}
		fmt.Fprintf(env.Stdout, "[%d] %-6s %-10s %s  (%s)  %s%s\n", number(items, i), it.Kind, human(it.Size), it.Name, it.Created.Local().Format("2006-01-02 15:04"), it.ID, from)
	}
}
