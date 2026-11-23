package phrase

// MediaCommand — команда колонке проиграть url как радиопоток. appendTo=true
// дописывает трек в текущий плейлист, false — заменяет плейлист им.
func MediaCommand(url, title, phraseID string, appendTo bool) map[string]any {
	if title == "" {
		title = "My stream"
	}
	stat := `{"audio_id_source":"radio","skill":"radio","audio_url":"` + url + `","mode":"default"}`
	src := map[string]any{
		"artist": "Capsula", "media_type": "radio", "type": "radio",
		"uid": url, "phrase_id": phraseID, "skill_name": "radio", "stat_flags": stat,
	}
	return map[string]any{
		"type": "media", "media_type": 2, "url": url,
		"autoplay": true, "append": appendTo, "kws_skip": nil,
		"event_media_end": nil, "action_text": "", "content_value": map[string]any{},
		"need_vk_session": nil, "page_token": nil, "title": title, "stat_flags": stat,
		"meta": map[string]any{
			"artist": "Capsula", "title": title, "url": url,
			"stat_flags": stat, "source": src,
		},
	}
}
