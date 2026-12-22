module Sample //# def module Sample

type Reader = //# def interface Sample.Reader
    abstract member Read: unit -> int //# def method Sample.Reader.Read

type Counter(value: int) = //# def class Sample.Counter
    member _.Value = value //# def property Sample.Counter.Value
    member this.Total() = this.Value * 2 //# def method Sample.Counter.Total; ref Value
    interface Reader with //# ref Reader; impl Counter of Reader
        member _.Read() = value //# def method Sample.Counter.Read

let twice n = n * 2 //# def function Sample.twice

let report (item: Counter) = //# def function Sample.report; ref Counter
    item.Total() |> twice //# ref Total; ref twice; call Sample.report -> Sample.Counter.Total; call Sample.report -> Sample.twice

let run () = //# def function Sample.run
    let item = Counter(3) //# ref Counter
    report item //# ref report; call Sample.run -> Sample.report
