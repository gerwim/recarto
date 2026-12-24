# Recarto

This repo uses **Recarto** for memory that persists across sessions and a code graph.

Load tools from the `recarto` MCP server on demand. Skip lookups when context suffices.

- Start with `get_task_context` for code and settings, plus memories and bugs. Pass the original question as `task` with `evidence="auto_v1"`. Use `include_snippet=true` for one body or `evidence="passages_v1"` for related steps. Optional `candidate_symbols` can suggest API names.
- Map features with `overview=true`. Fill gaps with `get_code_snippet`. Use `search_graph` for symbols, `get_file_outline` for structure and `search_content` for text.
- Check callers and tests via `analyze_impact`. Verify links via `find_references` or `trace_call_path`.
- Use `find_implementations` for subtypes, `find_annotated` for attributes, `query_graph` for filters, `get_architecture` for modules and `get_graph_delta` for changes.
- Use `recall_memory`, `search_bugs` or `list_memory` for history. Read missing details via `get_memory`. Verify stale notes with `rate_memory`. Remove errors with `forget_memory`.
- Save lessons with `record_memory` and fixes with `record_bug`. Anchor each bug, decision or do-not-repeat to files or symbols so it returns when code is read or edited.
- Record a `preference` only when a clear correction or explicit style or workflow choice applies to future tasks.
- Track work as a `todo`. Close it with `complete_todo`.
- Use `report_recarto_issue` for Recarto problems. Omit private code.
