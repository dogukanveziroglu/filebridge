package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"text/tabwriter"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// showPreview shows some entries of a preview: where each one leads, which files it reads, and what is different.
func (r *importRun) showPreview(ctx context.Context, w io.Writer, preview wire.Import, entries []wire.ImportEntry) error {
	from := preview.Path
	if len(r.files) > 0 {
		from = strings.Join(r.files[:min(len(r.files), 3)], ", ")
		if more := len(r.files) - 3; more > 0 {
			from += fmt.Sprintf(" and %d more", more)
		}
	}
	say(w, "From %s\n", from)
	sayWarnings(w, preview)
	if len(entries) == 0 {
		say(w, "No connection is in there.\n")
		return nil
	}
	labels, err := r.labels(ctx, entries)
	if err != nil {
		return err
	}
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	say(table, "\n  NAME\tTYPE\tSTATE\tLEADS TO\n")
	for _, e := range entries {
		form, err := r.form(ctx, e.Type)
		if err != nil {
			return err
		}
		places := leadsTo(e, form)
		say(table, "  %s\t%s\t%s\t%s\n", e.Key, e.Type, stateWords(e, labels), places[0])
		for _, place := range places[1:] {
			say(table, "  \t\t\t%s\n", place)
		}
	}
	if err := table.Flush(); err != nil {
		return err
	}
	blocked := withState(entries, wire.ImportBlocked)
	possible := withState(entries, wire.ImportReady, wire.ImportNeeds, wire.ImportKnown)
	isMissing := func(e wire.ImportEntry, n wire.ImportNote) bool {
		return n.Field != "" && slices.Contains(e.Needs, n.Field)
	}
	sayNotes(w, "Why something cannot be imported:", blocked, func(wire.ImportEntry, wire.ImportNote) bool { return true })
	sayNotes(w, "What is missing:", withState(entries, wire.ImportNeeds), isMissing)
	if !preview.Agent && slices.ContainsFunc(possible, func(e wire.ImportEntry) bool { return isSSH(e) && r.agentHelps(e.Needs...) }) {
		say(w, "\nThe SSH agent cannot be used: the engine was started without it.\n")
	}
	sayNotes(w, "What is different or left out:", possible, func(e wire.ImportEntry, n wire.ImportNote) bool {
		// The table has the files already. It has most addresses too, but only the note says what goes there. Whoever takes
		// something a second time hears of its sign-in afterwards.
		return !isMissing(e, n) && n.Code != "reads_file" && !(n.Code == signInLater && e.State == wire.ImportKnown)
	})
	if err := r.sayRenewals(ctx, w, entries); err != nil {
		return err
	}
	if len(entries) > 1 {
		ready, byName := len(suggested(entries)), ""
		if n := len(withState(entries, wire.ImportReady)) - ready; n > 0 {
			byName = fmt.Sprintf(", %d only by name", n)
		}
		say(w, "\n%d ready%s, %d with something missing, %d already there, %d that cannot be imported\n",
			ready, byName, len(withState(entries, wire.ImportNeeds)), len(withState(entries, wire.ImportKnown)), len(blocked))
	}
	return nil
}

// sayWarnings says what is wrong with the file as a whole, such as a part of it that was left out.
func sayWarnings(w io.Writer, preview wire.Import) {
	for _, warning := range preview.Warnings {
		say(w, "Warning: %s\n", warning)
	}
}

// agentHelps reports whether the SSH agent can take the place of one of these options of a server with SSH. Without a key file, SSH and the
// programs for file transfers ask the agent too, so that can also be a password. For rclone, the engine takes it by itself.
func (r *importRun) agentHelps(fields ...string) bool {
	return slices.Contains(fields, keyPassphrase) || r.source != wire.ImportRclone && slices.Contains(fields, "pass")
}

func isSSH(e wire.ImportEntry) bool { return e.Type == "sftp" || e.Type == onlyAWay }

// isOpen are the options that an entry can lack and that are no secret.
var isOpen = map[string]bool{"user": true, "account": true, "share_name": true}

// sayRenewals says what is there already with another sign-in, password or key than in the file, and what gives it the new one.
func (r *importRun) sayRenewals(ctx context.Context, w io.Writer, entries []wire.ImportEntry) error {
	for _, about := range []struct{ code, text string }{
		{otherSignIn, "There already, but with another sign-in than in the file. If one does not work, sign in again:"},
		{otherSecret, "There already, but with another password or key. If one does not work any more, give it the new one:"},
	} {
		known := knownWith(entries, about.code)
		if len(known) > 0 {
			say(w, "\n%s\n", about.text)
		}
		for _, e := range known {
			if err := r.sayRenewal(ctx, w, e); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *importRun) sayRenewal(ctx context.Context, w io.Writer, e wire.ImportEntry) error {
	form, err := r.form(ctx, e.Type)
	if err != nil {
		return err
	}
	// What the file has is what can be new.
	in := wire.Connection{ID: e.SameAs, Type: e.Type, Options: map[string]wire.OptionValue{}}
	maps.Copy(in.Options, e.Options)
	for _, field := range e.Needs {
		in.Options[field] = wire.OptionValue{Set: true}
	}
	if in.Options["key_file"].Value != "" {
		var saved wire.Connection
		if _, err := r.call(ctx, http.MethodGet, connectionPath(e.SameAs, ""), nil, &saved); err != nil {
			return err
		}
		if saved.Options["key_file"].Value == "" && !saved.Options["key_pem"].Set {
			say(w, "  %s: the file has a key for it, and the saved connection has none. To use the key, remove the connection and import it again: %s\n",
				e.Key, r.command("connections", "rm", e.SameAs))
			if !in.Options["pass"].Set {
				return nil
			}
			delete(in.Options, keyPassphrase)
		}
	}
	renewal := r.renewalOf(in, form)
	command := cmp.Or(renewal.password, renewal.signIn)
	if hasNote(e, otherSignIn) {
		command = cmp.Or(renewal.signIn, renewal.password)
	}
	if command == "" { // such as for a key in a file of its own
		say(w, "  %s\n", e.Key)
		return nil
	}
	say(w, "  %s: %s\n", e.Key, command)
	return nil
}

// form returns the options of a provider, and nothing for one that filebridge does not know.
func (r *importRun) form(ctx context.Context, typ string) (form wire.Provider, err error) {
	if form, ok := r.forms[typ]; ok || typ == "" {
		return form, nil
	}
	if _, err := r.call(ctx, http.MethodGet, providerPath(typ), nil, &form); err != nil && wire.CodeOf(err) != wire.CodeNotFound {
		return form, err
	}
	if r.forms == nil {
		r.forms = map[string]wire.Provider{}
	}
	r.forms[typ] = form
	return form, nil
}

// labels returns the names of the connections that some entries are like, by their ids.
func (r *importRun) labels(ctx context.Context, entries []wire.ImportEntry) (map[string]string, error) {
	labels := map[string]string{}
	if !hasKnown(entries) {
		return labels, nil
	}
	var all []wire.Connection
	if _, err := r.call(ctx, http.MethodGet, "/v1/connections", nil, &all); err != nil {
		return nil, err
	}
	for _, c := range all {
		labels[c.ID] = c.Label
	}
	return labels, nil
}

func hasKnown(entries []wire.ImportEntry) bool {
	for _, e := range entries {
		if e.SameAs != "" {
			return true
		}
	}
	return false
}

// leadsTo says where a connection goes, and then line by line what else a user should know before saving it. A file can
// come from somebody else, so nothing that gets a password or a sign-in stays hidden: servers, proxies and the
// addresses for tokens.
func leadsTo(e wire.ImportEntry, form wire.Provider) []string {
	place := ""
	var more, account []string
	for i, folder := range e.BuildsOn {
		on := folder.Entry + ": " + folder.Path
		if folder.Entry == "" {
			on = ourNames.OnThisComputer(folder.Path) + " on this computer"
		}
		if folder.Name != "" {
			on = folder.Name + " = " + on
		}
		if on = strings.TrimSpace(on); i == 0 {
			place = on
		} else {
			more = append(more, on)
		}
	}
	if host := e.Options["host"].Value; host != "" {
		if port := e.Options["port"].Value; port != "" {
			host = net.JoinHostPort(strings.Trim(host, "[]"), port) // an address of IPv6 can have them already
		}
		if user := e.Options["user"].Value; user != "" {
			host = user + "@" + host
		}
		place = host
	}
	seen := map[string]bool{"host": true}
	for _, f := range form.Fields { // a name can be there several times, for example once for each kind of S3
		value := e.Options[f.Name].Value
		if seen[f.Name] || value == "" {
			continue
		}
		seen[f.Name] = true
		switch class := policy.Class(f.Class); {
		case class == policy.URL && place == "" && (f.Name == "url" || f.Name == "endpoint"):
			place = value
		case class == policy.File || policy.NamesServer(class, e.Type, f.Name):
			more = append(more, f.Name+": "+value)
		case policy.TellsApart(f.Name):
			account = append(account, f.Name+": "+value)
		}
	}
	if e.Options["host"].Value == "" { // or the user is in front of the server
		more = append(more, account...)
	}
	if place == "" {
		place = strings.Join(e.LeadsTo, ", ")
	} else if len(e.LeadsTo) > 0 && len(e.BuildsOn) == 0 {
		more = slices.Insert(more, 0, "through: "+strings.Join(e.LeadsTo, ", "))
	}
	if e.Root != "" {
		more = append(more, "folder: "+e.Root)
	}
	if e.Start != "" {
		more = append(more, "begins in: "+e.Start)
	}
	if e.DownloadTo != "" { // where files of others end up on this computer
		more = append(more, "downloads to: "+e.DownloadTo)
	}
	if len(e.Groups) > 0 {
		more = append(more, "groups: "+strings.Join(e.Groups, ", "))
	}
	if e.ServerKey != nil {
		more = append(more, "server key: "+keyWords(*e.ServerKey))
	}
	if e.Label != e.Key && e.Label != "" && e.State != wire.ImportKnown { // which is rarely taken again
		more = append(more, "new name: "+e.Label)
	}
	if place != "" {
		return append([]string{place}, more...)
	}
	if len(more) == 0 {
		return []string{"-"} // the service of this type
	}
	return more
}

func keyWords(k wire.ImportKey) string { return k.Address + ", " + k.KeyType + " " + k.Fingerprint }

func stateWords(e wire.ImportEntry, labels map[string]string) string {
	switch e.State {
	case wire.ImportReady:
		if !e.Suggested {
			return "ready, but only by name"
		}
		return "ready"
	case wire.ImportNeeds:
		needs := make([]string, len(e.Needs))
		for i, field := range e.Needs {
			needs[i] = needWords(field)
		}
		return "needs " + strings.Join(needs, " and ")
	case wire.ImportKnown:
		if label, ok := labels[e.SameAs]; ok {
			return fmt.Sprintf(`already there as "%s"`, label)
		}
		return "already there"
	case wire.ImportBlocked:
		return "cannot be imported"
	}
	return string(e.State)
}

func needWords(field string) string {
	switch field {
	case keyPassphrase:
		return "the passphrase of its key"
	case "pass", "password":
		return "the password"
	case "user":
		return "the user name"
	case "access_key_id":
		return "the access key"
	case "secret_access_key":
		return "the secret key"
	case "key":
		return "the key of the account"
	case "account":
		return "the name of the account"
	case "share_name":
		return "the name of the share"
	}
	return "the option " + field
}

// sayNotes says each of the wanted notes once, with the names of the entries that it is about.
func sayNotes(w io.Writer, title string, entries []wire.ImportEntry, wanted func(wire.ImportEntry, wire.ImportNote) bool) {
	var texts []string
	about := map[string][]wire.ImportEntry{}
	for _, e := range entries {
		for _, n := range e.Notes {
			if !wanted(e, n) {
				continue
			}
			if about[n.Message] == nil {
				texts = append(texts, n.Message)
			}
			if all := about[n.Message]; len(all) == 0 || all[len(all)-1].Key != e.Key {
				about[n.Message] = append(all, e)
			}
		}
	}
	if len(texts) == 0 {
		return
	}
	say(w, "\n%s\n", title)
	for _, text := range texts {
		say(w, "  %s: %s\n", names(about[text]), text)
	}
}

// names lists entries, but not hundreds of them.
func names(entries []wire.ImportEntry) string {
	var all []string
	for _, e := range entries[:min(len(entries), mostNames)] {
		all = append(all, e.Key)
	}
	text := strings.Join(all, ", ")
	if more := len(entries) - mostNames; more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	return text
}

// reasons completes a sentence with the notes of an entry.
func reasons(e wire.ImportEntry) string {
	var texts []string
	for _, n := range e.Notes {
		texts = append(texts, strings.TrimSuffix(n.Message, "."))
	}
	if len(texts) == 0 {
		return ""
	}
	return ": " + strings.Join(texts, ". ")
}
