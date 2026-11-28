package main

import (
	"context"
	"fmt"
	"time"
)

// nextStepTimeout bounds the server check of a bare `kolo`.
const nextStepTimeout = 3 * time.Second

// nextStep follows the usage of a bare `kolo` with what to do next
// (0106): connect this computer when no profile runs a runner here, or the
// server's next onboarding step for the profile's person.
func (a *app) nextStep() {
	st, err := a.openStore()
	if err != nil {
		return
	}
	f, err := st.Load()
	if err != nil {
		return
	}
	runner := false
	for _, p := range f.Profiles {
		if p != nil && p.Runner != nil {
			runner = true
		}
	}
	connect := func(url string) {
		if url == "" {
			url = "https://<your Agora>"
		}
		fmt.Fprintf(a.stderr, "\nNext step: this computer doesn't run your agents yet. Connect it to Agora:\n  curl -fsSL %s/install | sh\n(or, with kolo already installed: kolo connect %s)\n", url, url)
	}
	r, err := st.Resolve(a.profile)
	if err != nil {
		if !runner {
			url := ""
			if r != nil {
				url = r.URL
			}
			connect(url)
		}
		return
	}
	c, _, err := a.client(nil)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(a.ctx, nextStepTimeout)
	defer cancel()
	me, _, err := c.Whoami(ctx)
	if err != nil || me.Onboarding == nil {
		if !runner {
			connect(r.URL)
		}
		return
	}
	o := me.Onboarding
	switch {
	case o.Stage == "done":
	case o.Stage == "connect_computer" || (!runner && o.Runners == 0):
		connect(r.URL)
	case o.Next != "":
		fmt.Fprintf(a.stderr, "\nNext step: %s\n", o.Next)
	}
}
