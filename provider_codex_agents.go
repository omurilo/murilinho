package main

import (
	"os"
	"path"
	"path/filepath"
)

// Codex runs each subagent in a thread of its own, inside the process of the
// request. The controller follows the ones that this request opened, so that
// their actions pass the same decisions and nothing is published before they
// finish.
type codexChild struct {
	role, turn, step string
	live, named      bool
}

// codexAgents writes the agents of the request for Codex to read. They belong
// to this run: nothing changes in the owner's own Codex configuration.
func codexAgents(dir, definitions, model string) (Event, error) {
	agents := Event{}
	if modelID.MatchString(model) {
		agents["default_subagent_model"] = model
	}
	for name, raw := range panelDecode(definitions) {
		a := providerObject(raw)
		// JSON strings are valid TOML strings.
		text := "name = " + jsonText(name) + "\ndescription = " + jsonText(a.str("description")) + "\ndeveloper_instructions = " + jsonText(a.str("prompt")) + "\n"
		if m := a.str("model"); modelID.MatchString(m) && m != "inherit" {
			text += "model = " + jsonText(m) + "\n"
		}
		file := filepath.Join(dir, name+".toml")
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			return nil, err
		}
		agents[name] = Event{"description": a.str("description"), "config_file": file}
	}
	return agents, nil
}

// learn keeps what an approval needs, in the order the engine sent it, even
// while the reply of a call is awaited.
func (c *codexTransport) learn(ev Event) {
	p := providerObject(ev["params"])
	thread, item := p.str("threadId"), providerObject(p["item"])
	child := c.children[thread]
	switch ev.str("method") {
	case "turn/started":
		if child != nil {
			child.turn = providerObject(p["turn"]).str("id")
		}
	case "item/started", "item/completed":
		if thread != "" && thread != c.session && child == nil {
			return
		}
		switch item.str("type") {
		case "fileChange":
			if id := item.str("id"); id != "" && ev.str("method") == "item/started" {
				if c.files == nil {
					c.files = map[string]any{}
				}
				c.files[id] = item["changes"]
			} else {
				delete(c.files, id)
			}
		case "subAgentActivity":
			if item.str("kind") == "started" {
				c.adopt(item.str("agentThreadId"), item.str("id"))
			}
		case "collabAgentToolCall":
			// Models with the earlier subagents report them this way.
			ids, _ := item["receiverThreadIds"].([]any)
			for _, id := range ids {
				id, _ := id.(string)
				if item.str("tool") == "spawnAgent" {
					c.adopt(id, item.str("id"))
				}
			}
		}
	}
}

// follow keeps who is working, in the order the request handles the events: an
// answer written before a subagent finished does not know its result.
func (c *codexTransport) follow(method string, p Event) {
	if child := c.children[p.str("threadId")]; child != nil {
		switch method {
		case "turn/started":
			child.live = true
		case "turn/completed", "thread/closed":
			child.live = false
		}
	}
	item := providerObject(p["item"])
	if child := c.children[item.str("agentThreadId")]; child != nil && panelIn(item.str("kind"), "completed", "interrupted") {
		child.live = false
	}
	for id, state := range providerObject(item["agentsStates"]) {
		if child := c.children[id]; child != nil && !panelIn(providerObject(state).str("status"), "pendingInit", "running") {
			child.live = false
		}
	}
}

// unmet reports an approval of a subagent whose role is not known yet. It waits
// for the role, because the reviewer does not change files.
func (c *codexTransport) unmet(ev Event) bool {
	child := c.children[providerObject(ev["params"]).str("threadId")]
	return child != nil && !child.named && panelIn(ev.str("method"), codexCommand, codexFile)
}

func (c *codexTransport) adopt(id, step string) {
	if id == "" || id == c.session || c.children[id] != nil {
		return
	}
	if c.children == nil {
		c.children = map[string]*codexChild{}
	}
	c.children[id] = &codexChild{live: true, step: step}
}

func (c *codexTransport) working() bool {
	for _, child := range c.children {
		if child.live {
			return true
		}
	}
	return false
}

// meet finds the role of each new subagent and shows it as a step. Without an
// answer it stays as a common one.
func (c *codexTransport) meet(id string) error {
	child := c.children[id]
	if child == nil || child.named {
		return nil
	}
	child.named = true
	if r, err := c.rpc("thread/read", Event{"threadId": id, "includeTurns": false}); err == nil {
		child.role = providerObject(r["thread"]).str("agentRole")
	}
	name := child.role
	if panelIn(name, "", "default", "worker") {
		name = "executor"
	}
	in := Event{"tool_name": "Agent", "input": Event{"subagent_type": child.role}}
	if c.request.Refuse != nil {
		c.request.Refuse(claudeTool, in) // notes the independent review
	}
	return c.observe(Event{"type": "item.started", "item": Event{"type": "tool_use", "id": child.step, "name": "Agent", "input": Event{"description": "subagente " + name, "subagent_type": child.role}}})
}

// childEvent records what a subagent does. Its messages are for the engine that
// called it, and never become the answer.
func (c *codexTransport) childEvent(id string, ev, p Event) error {
	child := c.children[id]
	switch ev.str("method") {
	case "item/started", "item/completed":
		if item := providerObject(p["item"]); item.str("type") != "agentMessage" {
			return c.item(ev.str("method"), item)
		}
	case "thread/tokenUsage/updated":
		c.spend(id, providerObject(p["tokenUsage"]))
	case "turn/completed":
		failed := providerObject(p["turn"]).str("status") == "failed"
		return c.observe(Event{"type": "item.completed", "item": Event{"type": "tool_result", "tool_use_id": child.step, "is_error": failed}})
	}
	return nil
}

// spend adds the consumption of a thread in this run. What it had used before
// the run stays out.
func (c *codexTransport) spend(thread string, u Event) {
	total, last := providerUsage(u["total"]), providerUsage(u["last"])
	if c.base == nil {
		c.base, c.spent = map[string]map[string]int{}, map[string]map[string]int{}
	}
	if c.base[thread] == nil {
		c.base[thread] = map[string]int{}
		for k, v := range total {
			c.base[thread][k] = max(0, v-last[k])
		}
	}
	for k, v := range total {
		total[k] = max(0, v-c.base[thread][k])
	}
	c.spent[thread] = total
	c.usage = map[string]int{}
	for _, one := range c.spent {
		for k, v := range one {
			c.usage[k] += v
		}
	}
}

// outOfReach tells why a change of files is refused without ending the run: an
// agent that only reads, or the specialist in charge.
func (c *codexTransport) outOfReach(p Event) string {
	if c.refused >= maxRefusals {
		return ""
	}
	if child := c.children[p.str("threadId")]; child != nil && panelIn(child.role, reviewAgent, plannerAgent) {
		return "O agente " + child.role + " só lê. Devolva a sugestão na resposta."
	}
	for _, change := range slackItems(p["changes"]) {
		file := change.str("path")
		if file != "" && !path.IsAbs(file) {
			file = filepath.Join(c.request.Root, file)
		}
		if why := c.outOfWay(Event{"tool_name": "Edit", "input": Event{"file_path": file}}); why != "" {
			return why
		}
	}
	return ""
}

// explain delivers the reason of a refusal, which the approval of Codex does
// not carry. Losing it changes nothing: the action was already refused.
func (c *codexTransport) explain() {
	notes := c.notes
	c.notes = nil
	for _, n := range notes {
		_, _ = c.rpc("turn/steer", Event{"threadId": n["threadId"], "expectedTurnId": n["turnId"], "input": codexInput("AVISO DO CONTROLADOR. A alteração de arquivo foi recusada. " + n.str("why"))})
	}
}

const gatherPrompt = "AVISO DO CONTROLADOR, não é mensagem de quem pediu. Os subagentes que ainda trabalhavam terminaram. Tua resposta ainda não foi publicada. Confira o resultado deles, siga o que faltar e escreva a resposta final inteira, com o bloco de contexto, porque só ela será publicada."
