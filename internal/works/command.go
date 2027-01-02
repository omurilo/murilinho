package works

import "database/sql"

// Command lists the specialists, or changes the one of a thread. inThread says
// whether the message was sent inside the thread of a work.
func Command(tx *sql.Tx, root, conversation, requester string, id int64, inThread bool, name string) (string, error) {
	list, problems := Catalog(root)
	w, err := currentWork(tx, conversation, requester)
	if err != nil {
		return "", err
	}
	if name == "" || name == "status" {
		out := "Especialistas"
		for _, s := range list {
			out += "\n• " + s.Name + " · " + s.When
		}
		for _, p := range problems {
			out += "\n⚠️ Não usei " + p
		}
		if w != nil {
			return out + "\n\nNesta thread: " + Line(w) + ". Para trocar, envie especialista NOME. Para encerrar, especialista nenhum.", nil
		}
		return out + "\n\nEu escolho pelo pedido. Para escolher você, envie especialista NOME na thread.", nil
	}
	if name == "nenhum" || name == "encerrar" {
		if w == nil {
			return "Nenhum trabalho aberto nesta thread.", nil
		}
		_, err := closeWork(tx, w, id, Stopped, "encerrado por quem pediu")
		return "Trabalho encerrado. Os próximos pedidos daqui seguem sem fases, a menos que um novo trabalho comece.", err
	}
	s, ok := Specialist{}, false
	for _, one := range list {
		if one.Name == name {
			s, ok = one, true
		}
	}
	if !ok {
		return "Não conheço o especialista " + name + ". Envie especialistas para ver a lista.", nil
	}
	if !inThread {
		return "Envie especialista " + name + " dentro da thread do trabalho.", nil
	}
	switch {
	case w == nil:
		_, err = Create(tx, conversation, requester, id, 0, "", s)
	case w.Name == name:
		return "Este trabalho já está com o especialista " + name + ".", nil
	default:
		err = switchWork(tx, w, id, s)
	}
	return "Especialista " + name + " nesta thread, a partir do próximo pedido. As fases começam do início.", err
}
