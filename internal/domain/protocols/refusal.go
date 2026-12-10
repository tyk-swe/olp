package protocols

func (t *streamTranslator) refusalDelta(text string) error {
	if text == "" {
		return nil
	}
	if err := t.start(t.id); err != nil {
		return err
	}
	t.refused = true
	emitter, ok := t.emitter.(interface{ refusalDelta(string) error })
	if !ok {
		return t.textDelta(text)
	}
	if err := t.reserve(len(text)); err != nil {
		return err
	}
	t.refusal.WriteString(text)
	return emitter.refusalDelta(text)
}

func (t *chatEmitter) refusalDelta(text string) error {
	return t.emitChatDeltaString("refusal", text)
}

func (t *responsesEmitter) refusalDelta(text string) error {
	if t.refusalBlock == nil {
		index := t.nextBlock
		t.nextBlock++
		t.refusalBlock = &index
		item := Object{"id": raw("ref_" + t.id), "type": raw("message"), "role": raw("assistant"), "status": raw("in_progress"), "content": raw([]any{})}
		if e := t.send("response.output_item.added", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.output_item.added"), "output_index": raw(index), "item": raw(item)}); e != nil {
			return e
		}
		if e := t.send("response.content_part.added", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.content_part.added"), "output_index": raw(index), "item_id": raw("ref_" + t.id), "content_index": raw(0), "part": raw(Object{"type": raw("refusal"), "refusal": raw("")})}); e != nil {
			return e
		}
	}
	return t.send("response.refusal.delta", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.refusal.delta"), "item_id": raw("ref_" + t.id), "output_index": raw(*t.refusalBlock), "content_index": raw(0), "delta": raw(text)})
}

func (t *responsesEmitter) finishRefusal(index int, refusal string) (Object, error) {
	if e := t.send("response.refusal.done", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.refusal.done"), "item_id": raw("ref_" + t.id), "output_index": raw(index), "content_index": raw(0), "refusal": raw(refusal)}); e != nil {
		return nil, e
	}
	part := Object{"type": raw("refusal"), "refusal": raw(refusal)}
	if e := t.send("response.content_part.done", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.content_part.done"), "item_id": raw("ref_" + t.id), "output_index": raw(index), "content_index": raw(0), "part": raw(part)}); e != nil {
		return nil, e
	}
	return Object{"id": raw("ref_" + t.id), "type": raw("message"), "role": raw("assistant"), "status": raw("completed"), "content": raw([]Object{part})}, nil
}
