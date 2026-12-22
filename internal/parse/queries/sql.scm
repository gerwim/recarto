(create_schema (identifier) @name) @definition.namespace
(create_table (object_reference name: (identifier) @name)) @definition.table
[(create_view (object_reference name: (identifier) @name))
 (create_materialized_view (object_reference name: (identifier) @name))] @definition.view
(create_index column: (identifier) @name) @definition.index
(create_type (object_reference name: (identifier) @name)) @definition.type
(create_sequence (object_reference name: (identifier) @name)) @definition.sequence
(create_trigger (keyword_trigger) . (object_reference name: (identifier) @name)) @definition.trigger
[(create_function (keyword_function) . (object_reference name: (identifier) @name))
 (create_procedure (keyword_procedure) . (object_reference name: (identifier) @name))] @definition.function

; Relations, not column qualifiers: in SELECT a.id FROM account AS a,
; only account names an object. Preserve explicit schema qualification.
[(relation (object_reference name: (identifier) @name) @reference.table)
 (from (object_reference name: (identifier) @name) @reference.table)
 (insert (object_reference name: (identifier) @name) @reference.table)
 (alter_table (object_reference name: (identifier) @name) @reference.table)
 (create_index (object_reference name: (identifier) @name) @reference.table)
 (create_trigger (keyword_on) . (object_reference name: (identifier) @name) @reference.table)
 (_ (keyword_references) . (object_reference name: (identifier) @name) @reference.table)]
(invocation (object_reference name: (identifier) @name) @reference.call)
(create_trigger (keyword_function) . (object_reference name: (identifier) @name) @reference.call)
