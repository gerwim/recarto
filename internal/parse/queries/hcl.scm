; Terraform addresses differ from the block labels in the source.
; Only top-level blocks can define resources. Nested blocks configure them.
(config_file (body
  (block . (identifier) @type.name
    . [(string_lit (template_literal) @name) (identifier) @name]
    . (block_start)) @definition.block))
(config_file (body
  (block . (identifier) @type.name
    . [(string_lit (template_literal) @recv.type) (identifier) @recv.type]
    . [(string_lit (template_literal) @name) (identifier) @name]
    . (block_start)) @definition.block))
(config_file (body
  (block . (identifier) @_locals
    (body (attribute . (identifier) @name) @definition.local)
    (#eq? @_locals "locals"))))
(config_file (body (attribute . (identifier) @name) @definition.binding))

(function_call . (identifier) @name) @reference.call
(variable_expr (identifier) @name) @reference.address
