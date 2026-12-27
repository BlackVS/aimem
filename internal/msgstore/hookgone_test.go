package msgstore

import "testing"

// A delivery whose hook has ended by its last check before the commit
// changes nothing: no status, no reminder of a reply set or ended. The next
// point gives the message once.
func TestDeliverForAHookThatIsGone(t *testing.T) {
	gone := func() bool { return true }
	for _, point := range []string{PointStart, PointPrompt, PointStop, PointStep} {
		t.Run(point, func(t *testing.T) {
			s := world(t, "a", "b")
			m := send(t, s, "a", crit("now", "b"))
			d, err := s.Deliver("b", "s-b", DeliverRequest{Point: point, Gone: gone})
			if err != nil || d.Text != "" || statusOf(t, s, m, "b") != "accepted" || dueRows(t, s, "b") != 0 {
				t.Fatalf("%+v %v", d, err)
			}
			d, err = s.Deliver("b", "s-b", DeliverRequest{Point: point, Gone: func() bool { return false }})
			if err != nil || len(d.Read) != 1 || d.Read[0] != m.Address {
				t.Fatalf("the next: %+v %v", d, err)
			}
			// The reminder that is due now stays for a living hook.
			due := dueRows(t, s, "b")
			if _, err := s.Deliver("b", "s-b", DeliverRequest{Point: PointStop, Gone: gone}); err != nil || due != 1 || dueRows(t, s, "b") != due {
				t.Fatalf("%d reminders, then %d: %v", due, dueRows(t, s, "b"), err)
			}
			if d := deliver(t, s, "b", PointStop); len(d.Repeated) != 1 {
				t.Fatalf("the reminder: %+v", d)
			}
		})
	}
}
