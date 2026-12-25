package sample; //# def namespace sample

class Meter { //# def class sample.Meter
    int scale() { //# def method sample.Meter.scale
        return 1;
    }

    int scale(int factor, int... values) { //# def method sample.Meter.scale
        int totalValue = 0;
        for (int value : values) totalValue += value;
        return factor * totalValue;
    }
}

final class Batch extends Meter { //# def class sample.Batch; ref Meter; impl Batch of Meter
    private int fee(boolean waived) { //# def method sample.Batch.fee
        return waived ? 0 : 1;
    }

    private int fee(int units) { //# def method sample.Batch.fee
        return units;
    }

    int cost() { //# def method sample.Batch.cost
        int charge = fee(2); //# ref fee; call sample.Batch.cost -> sample.Batch.fee
        return super.scale(charge, 3, 5); //# ref scale; call sample.Batch.cost -> sample.Meter.scale
    }

    private int count(boolean[] flags) { //# def method sample.Batch.count
        return flags.length;
    }

    private int count(Object[] items) { //# def method sample.Batch.count
        return items.length;
    }

    int total(String[][] groups, int[] prices) { //# def method sample.Batch.total
        int size = count(groups[0]); //# ref count; call sample.Batch.total -> sample.Batch.count
        int first = fee(prices[0]); //# ref fee; call sample.Batch.total -> sample.Batch.fee
        return size + first + fee(prices.length); //# ref fee; call sample.Batch.total -> sample.Batch.fee
    }
}
