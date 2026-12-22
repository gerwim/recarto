variable "environment" { ## def variable var.environment
  type = string
  default = "dev"
}

locals {
  label = upper(var.environment) ## def local local.label; ref environment; link label -> environment
}

resource "terraform_data" "sample" { ## def resource terraform_data.sample
  input = local.label ## ref label; link sample -> label
}

output "summary" { ## def output output.summary
  value = "Result: ${terraform_data.sample.output}" ## ref sample; link summary -> sample
}
