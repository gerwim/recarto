; Uppercase component references and namespaced component calls.
; Never count a closing tag or a lower-case DOM element as a call.
([
  (jsx_opening_element name: (identifier) @name)
  (jsx_self_closing_element name: (identifier) @name)
] @reference.creation (#match? @name "^[A-Z]"))
[
  (jsx_opening_element name: (member_expression property: (property_identifier) @name))
  (jsx_self_closing_element name: (member_expression property: (property_identifier) @name))
] @reference.creation
