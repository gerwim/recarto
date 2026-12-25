const std = @import("std");

const Counter = struct { //# def struct Counter
    value: u32,

    fn read(self: *const Counter) u32 { //# def method Counter.read; ref Counter
        return self.value;
    }

    fn total(self: *const Counter) u32 { //# def method Counter.total; ref Counter
        return twice(self.read()); //# ref read; ref twice; call Counter.total -> Counter.read; call Counter.total -> twice
    }
};

fn twice(value: u32) u32 { //# def function twice
    return value * 2;
}

test "counter" { //# def test counter
    const item = Counter{ .value = 3 }; //# ref Counter
    try std.testing.expectEqual(@as(u32, 6), item.total()); //# ref total
}
