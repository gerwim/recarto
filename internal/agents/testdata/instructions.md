# Recarto

This repo uses **Recarto** for memory that persists across sessions and a code graph.

Use the `recarto` MCP server. Load its tools on demand. Skip lookups when the context already answers the question.

- Start with `get_task_context` for symbols, calls, changes and tests, plus related memories and bugs. Set `include_snippet=true` for one body.
- For a feature, pass its name as `task` with `overview=true`. Check gaps with `get_code_snippet`. Find symbols via `search_graph` (optional `candidate_symbols`), structure via `get_file_outline` and text via `search_content`.
- Check callers and tests with `analyze_impact`. Verify uncertain links with `find_references` or `trace_call_path`.
- Use `find_implementations` for subtypes, `find_annotated` for attributes, `query_graph` for filters, `get_architecture` for modules and `get_graph_delta` for changes.
- Use `recall_memory`, `search_bugs` or `list_memory` for deeper history. Use `get_memory` only for missing details. Verify stale notes with `rate_memory`. Remove errors with `forget_memory`.
- Save durable lessons with `record_memory` and fixes with `record_bug`. Anchor each bug, decision or do-not-repeat to files or symbols so it returns when code is read or edited.
- Record a `preference` only when a clear correction or explicit style or workflow choice applies to future tasks.
- Track ongoing work as a `todo`. Close it with `complete_todo`.
- Use `report_recarto_issue` for Recarto problems. Omit private code.
