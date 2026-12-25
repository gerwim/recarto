twice <- function(value) { ## def function twice
  value * 2
}

total = function(values) { ## def function total
  twice(base::sum(values)) ## ref twice; call total -> twice
}

report <- function() { ## def function report
  total(c(1, 2)) ## ref total; call report -> total
}

stopifnot(report() == 6) ## ref report
