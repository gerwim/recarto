; Vue and Svelte script contents are raw text in the host tree. Delegate
; to the matching web grammar with the original byte and point range.
(script_element (raw_text) @script)
(script_element (start_tag (attribute
  (attribute_name) @_src (quoted_attribute_value (attribute_value) @name)))
  (#eq? @_src "src")) @reference.import

([(start_tag (tag_name) @name)
  (self_closing_tag (tag_name) @name)] @reference.creation
  (#match? @name "^[A-Z]"))
