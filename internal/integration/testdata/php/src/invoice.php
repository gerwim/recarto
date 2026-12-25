<?php
namespace Billing; //# def namespace Billing

use Sample\{Scaling as Numeric}; //# ref Sample; ref Scaling

class Invoice { //# def class Billing.Invoice
    use Numeric; //# impl Invoice of Scaling

    public function subtotal(int $price): int { //# def method Billing.Invoice.subtotal
        return $this->twice($price); //# ref twice; call Billing.Invoice.subtotal -> Sample.Scaling.twice
    }
}
