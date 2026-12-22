protocol Reader { //# def interface Reader
    func read() -> Int //# def method Reader.read
}

struct Counter: Reader { //# def struct Counter; ref Reader; impl Counter of Reader
    let value: Int //# def property Counter.value

    init(_ initial: Int) { //# def constructor Counter.init
        self.value = initial //# ref value
    }

    func read() -> Int { //# def method Counter.read
        return value //# ref value
    }
}

extension Counter { //# def impl Counter
    func total() -> Int { //# def method Counter.total
        return twice(self.read()) //# ref read; ref twice; call Counter.total -> twice; call Counter.total -> Counter.read
    }
}

func twice(_ n: Int) -> Int { //# def function twice
    return n * 2
}

func run() -> Int { //# def function run
    let item = Counter(3) //# ref Counter
    return item.total() //# ref total; call run -> Counter.total
}
