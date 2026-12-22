class Counter { ## def class Counter
    [int] $Value ## def property Counter.Value

    Counter([int]$initial) { ## def constructor Counter.Counter
        $this.Value = $initial ## ref Value
    }

    [int] Read() { ## def method Counter.Read
        return $this.Value ## ref Value
    }

    [int] Total() { ## def method Counter.Total
        return $this.Read() * 2 ## ref Read; call Counter.Total -> Counter.Read
    }
}

function Get-Total { ## def function Get-Total; ref Total
    param([Counter] $item) ## ref Counter
    $item.Total() ## ref Total; call Get-Total -> Counter.Total
}

function Start-Sample([int]$number) { ## def function Start-Sample
    $counter = [Counter]::new($number) ## ref Counter; call Start-Sample -> Counter.Counter
    Get-Total -item $counter ## ref Total; ref Get-Total; call Start-Sample -> Get-Total
}

Start-Sample 3 ## ref Start-Sample
