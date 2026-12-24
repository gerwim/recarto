export interface Reader<T> { //# def interface Reader
  read(): T; //# def method Reader.read
}

export interface Size extends Reader<number> {} //# def interface Size; ref Reader; impl Size of Reader

export type Count = number; //# def type Count

export class Counter implements Size { //# def class Counter; ref Size; impl Counter of Size
  read(): Count { //# def method Counter.read; ref Count
    return 3;
  }
}

export namespace Display { //# def namespace Display
  export class View {} //# def class Display.View
  export interface Label {} //# def interface Display.Label
}

export class Badge extends Display.View implements Display.Label {} //# def class Badge; ref Display; ref View; ref Label; impl Badge of Display.View; impl Badge of Display.Label
