module Sample ## def module Sample
  class Reader ## def class Sample.Reader
    def read ## def method Sample.Reader.read
      3
    end
  end

  class Counter < Reader ## def class Sample.Counter; ref Reader; impl Counter of Reader
    def total ## def method Sample.Counter.total
      twice(read()) ## ref read; ref twice; call Sample.Counter.total -> Sample.Counter.twice; call Sample.Counter.total -> Sample.Reader.read
    end

    def twice(value) ## def method Sample.Counter.twice
      value * 2
    end

    def self.start ## def method Sample.Counter.start
      counter = Counter.new ## ref Counter
      counter.total ## ref total; call Sample.Counter.start -> Sample.Counter.total
    end
  end
end

puts Sample::Counter.start ## ref Sample; ref Counter; ref start
