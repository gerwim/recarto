namespace Fixture.Core; //# def namespace Fixture.Core

public class CountPacket //# def class Fixture.Core.CountPacket
{
    public void SealPacket() { } //# def method Fixture.Core.CountPacket.SealPacket
}

public class TextPacket //# def class Fixture.Core.TextPacket
{
    public void SealPacket() { } //# def method Fixture.Core.TextPacket.SealPacket
}

public static class PacketFactory //# def class Fixture.Core.PacketFactory
{
    public static CountPacket BuildPacket(int number) => new(); //# def method Fixture.Core.PacketFactory.BuildPacket; ref CountPacket
    public static TextPacket BuildPacket(string text) => new(); //# def method Fixture.Core.PacketFactory.BuildPacket; ref TextPacket

    public static void SendPacket(string text) //# def method Fixture.Core.PacketFactory.SendPacket
    {
        BuildPacket(text).SealPacket(); //# ref BuildPacket; ref SealPacket; call SendPacket -> PacketFactory.BuildPacket; call SendPacket -> TextPacket.SealPacket
    }
}
