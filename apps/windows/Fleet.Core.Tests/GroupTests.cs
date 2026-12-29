// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.Core.Tests;

public sealed class GroupTests
{
    private static TagSet Tags(params (string Key, string Value)[] tags) => new(tags.Select(t => KeyValuePair.Create(t.Key, t.Value)));
    private static Server Server(string name, params (string Key, string Value)[] tags) => new Server(name, "", "", "", Health.Ok, null, null, null, "", []).Retag(Tags(tags));

    /// <summary>In which group the servers are after these changes.</summary>
    private static string After(IEnumerable<Server> servers, Dictionary<string, TagSet> changes) => string.Join(' ', servers.Select(s => $"{s.Name}:{s.Retag(changes.GetValueOrDefault(s.Name) ?? []).Group}"));

    private static string Told(Dictionary<string, TagSet> changes) => string.Join(' ', changes.OrderBy(c => c.Key).Select(c => $"{c.Key}({string.Join(',', c.Value.OrderBy(t => t.Key).Select(t => $"{t.Key}={t.Value}"))})"));

    [Fact]
    public void ATagSaysWhereAServerBelongs()
    {
        Assert.Equal("Production", Server("a", ("env", "prod")).Group);
        Assert.Equal("Qa", Server("a", ("environment", "qa"), ("role", "web")).Group);
        Assert.Equal("Online shop", Server("a", ("env", "prod"), ("group", "Online shop")).Group);
        Assert.Equal(GroupTag.Without, Server("a", ("role", "web")).Group);
        Assert.Equal(GroupTag.Without, new Api.ServerRow { Name = "a", Tags = new() { ["env"] = "", ["role"] = "web" } }.ToServer().Group);
        Assert.Equal(("env=prod", false, true), (GroupTag.Of(Tags(("env", "prod")))!.Expression, GroupTag.Of(Tags(("env", "prod")))!.CanBeRenamed, new GroupTag("Shop").CanBeRenamed));
        Assert.Null(GroupTag.Of(Tags(("role", "web"))));
    }

    [Fact]
    public void ANewGroupLeavesOtherTagsAlone()
    {
        Server[] all = [Server("a", ("env", "prod"), ("role", "web")), Server("b"), Server("c", ("env", "prod"))];
        var changes = new GroupTag("Shop").Changes(all, null, ["a", "b"]);
        Assert.Equal("a(group=Shop) b(group=Shop)", Told(changes));
        Assert.Equal("a:Shop b:Shop c:Production", After(all, changes));
        Assert.Equal(Tags(("env", "prod"), ("role", "web"), ("group", "Shop")), all[0].Retag(changes["a"]).Tags);
    }

    [Fact]
    public void WhoLeavesAGroupIsWhereItWasBefore()
    {
        Server[] all = [Server("a", ("env", "prod"), ("group", "Shop")), Server("b", ("group", "Shop")), Server("c", ("group", "Shop"))];
        var changes = new GroupTag("Shop").Changes(all, "Shop", ["c"]);
        Assert.Equal("a(group=) b(group=)", Told(changes));
        Assert.Equal("a:Production b:No group c:Shop", After(all, changes));
    }

    [Fact]
    public void AGroupGetsAnotherName()
    {
        Server[] all = [Server("a", ("group", "Shop")), Server("b", ("group", "Shop")), Server("c", ("env", "prod"))];
        Assert.Equal("a:Store b:Store c:Production", After(all, new GroupTag("Store").Changes(all, "Shop", ["a", "b"])));
    }

    /// <summary>The group of a tag that is there for other things, too, grows by that tag.</summary>
    [Fact]
    public void AServerJoinsTheGroupOfATag()
    {
        Server[] all = [Server("a", ("env", "prod")), Server("b", ("group", "Shop")), Server("c", ("environment", "production"))];
        var changes = new GroupTag("env", "prod").Changes(all, "Production", ["a", "b", "c"]);
        Assert.Equal("b(env=prod,group=)", Told(changes));
        Assert.Contains("b:Production", After(all, changes), StringComparison.Ordinal);
    }

    [Fact]
    public void AGroupWithTwoTagsIsLeftWithBoth()
    {
        Server[] all = [Server("a", ("env", "prod"), ("environment", "production"))];
        Assert.Equal("a:No group", After(all, new GroupTag("env", "prod").Changes(all, "Production", [])));
    }

    [Fact]
    public void GroupsAreThoseSomebodyHasMade()
    {
        Server[] all = [Server("b", ("group", "Shop")), Server("a"), Server("c", ("env", "prod")), Server("d", ("group", "Shop"))];
        var groups = ServerGroup.Of(all);
        Assert.Equal(["Shop b d", "Production c"], groups.Select(g => $"{g.Name} {string.Join(' ', g.Servers.Select(s => s.Name))}"));
        Assert.Equal(("Production", "role=db"), (ServerGroup.Named(groups, "env=prod"), ServerGroup.Named(groups, "role=db")));
    }

    /// <summary>All stands first, so that no server is ever hidden, and those without a group last, but only when there are any.</summary>
    [Fact]
    public void GroupsAreChosenInOneOrder()
    {
        Server[] all = [Server("a"), Server("b", ("group", "Shop")), Server("c", ("env", "prod")), Server("d", ("group", "Shop")), Server("e", ("role", "web"))];
        static string Said(IEnumerable<GroupChoice> choices) => string.Join(", ", choices.Select(c => $"{c.Title} {c.Count}"));
        Assert.Equal("All 5, Shop 2, Production 1, No group 2", Said(GroupChoice.Of(all)));
        Assert.Equal("All 3, Shop 2, Production 1", Said(GroupChoice.Of(all[1..4])));
        // Without any group these are all of them.
        Assert.Equal("All 2", Said(GroupChoice.Of([all[0], all[4]])));
        Assert.Equal("All 0", Said(GroupChoice.Of([])));
        // A server is put into none, into one there is, or into a new one.
        Assert.Equal(["No group", "Shop", "Production", "New group…"], GroupChoice.For(all).Select(c => c.Title));
        Assert.Equal(["", "Shop", "Production", GroupChoice.New], GroupChoice.For(all).Select(c => c.Id));
    }

    [Fact]
    public void AServerIsPutIntoAGroup()
    {
        Server[] all = [Server("a", ("env", "prod")), Server("b", ("group", "Shop"), ("role", "web"))];
        static string Said(TagSet tags) => string.Join(',', tags.OrderBy(t => t.Key).Select(t => $"{t.Key}={t.Value}"));
        // A group that is there keeps the tag it goes by, however its name is typed.
        Assert.Equal("env=prod", Said(Tagging.Blank("new").Into("Production", all)));
        Assert.Equal("env=prod", Said(Tagging.Blank("new").Into(" production ", all)));
        Assert.Equal("group=Mail", Said(Tagging.Blank("new").Into("Mail", all)));
        Assert.Equal("env=prod,group=", Said(all[1].Into("Production", all)));
        Assert.Equal("group=", Said(all[1].Into(null, all)));
        Assert.Empty(all[1].Into("Shop", all));
        Assert.Empty(Tagging.Blank("new").Into(null, all));
    }

    [Fact]
    public void ItIsSaidWhereAServerGoes()
    {
        Assert.Equal("It goes into no group. You find it under All", GroupTag.Place(null, 0));
        Assert.Equal("It goes into Production, with 6 other servers", GroupTag.Place("Production", 6));
        Assert.Equal("It goes into Storage, with 1 other server", GroupTag.Place("Storage", 1));
        Assert.Equal("It goes into Shop, a new group", GroupTag.Place("shop", null));
        Assert.Equal("Give the new group a name", GroupTag.Place("", null));
    }

    [Theory]
    [InlineData("Shop", true)]
    [InlineData("Shop, mail", false)]
    [InlineData("no group", false)]
    [InlineData(" All ", false)]
    [InlineData("prod", false)]
    public void ANameOfAGroupSaysOneThing(string name, bool fits) => Assert.Equal(fits, GroupTag.Problem(name, ["Production"]) is null);

    [Fact]
    public void TagsAreTyped()
    {
        Assert.Null(Tagging.Problem([("role", "web"), ("", ""), (" note ", "a = b")]));
        Assert.Equal("Two tags have the same name", Tagging.Problem([("role", "web"), ("role ", "db")]));
        Assert.Equal("The name of a tag is one word", Tagging.Problem([("my role", "web")]));
        Assert.Equal("A value cannot have a comma", Tagging.Problem([("role", "web,db")]));
        Assert.Equal(Tags(("role", "db"), ("old", ""), ("new", "1")), Tagging.Change(Tags(("role", "web"), ("old", "x"), ("env", "prod")), [("role", " db "), ("env", "prod"), ("new", "1"), ("empty", "")]));
        Assert.Empty(Tagging.Change(Tags(("env", "prod")), [("env", "prod")]));
    }

    /// <summary>A reading that says the same is the same server, also when its tags were read again.</summary>
    [Fact]
    public void SameTagsAreEqual()
    {
        Assert.Equal(Tags(("a", "1"), ("b", "2")), Tags(("b", "2"), ("a", "1")));
        Assert.NotEqual(Tags(("a", "1")), Tags(("a", "2")));
        Assert.Equal(Server("a", ("env", "prod")) with { CpuHistory = [] }, Server("a", ("env", "prod")) with { CpuHistory = [] });
    }
}

public sealed class TextEditTests
{
    [Theory]
    [InlineData("one\ntwo\n", false)]
    [InlineData("one\r\ntwo\r\n", false)]
    [InlineData("\uFEFFone\r\n\r\ntwo", false)]
    [InlineData("", false)]
    [InlineData("no end", false)]
    [InlineData("one\r\ntwo\n", true)]
    [InlineData("one\rtwo\n", true)]
    public void AFileKeepsTheEndsOfItsLines(string content, bool mixed)
    {
        var edit = new TextEdit(content);
        Assert.Equal((mixed, true, false), (edit.IsMixed, edit.Fits(edit.Shown), edit.IsChanged(edit.Shown)));
        Assert.DoesNotContain('\n', edit.Shown);
        if (!mixed) Assert.Equal(content, edit.Back(edit.Shown));
    }

    [Fact]
    public void OnlyWhatWasTypedChanges()
    {
        var edit = new TextEdit("one\r\ntwo\r\n");
        Assert.True(edit.IsChanged("one\rtwo\rthree\r"));
        Assert.Equal("one\r\ntwo\r\nthree\r\n", edit.Back("one\rtwo\rthree\r"));
        // A field that has dropped a character does not show the file any more.
        Assert.False(new TextEdit("a\u0001b").Fits("ab"));
    }

    [Fact]
    public void ArchivesAreKnownByTheirNames() =>
        Assert.Equal([true, true, false, false], new[] { ("a.TAR.gz", false), ("b.zip", false), ("c.zip", true), ("d.gz", false) }.Select(f => new FileEntry(f.Item1, "/" + f.Item1, f.Item2, false, 1, "").IsArchive));
}
