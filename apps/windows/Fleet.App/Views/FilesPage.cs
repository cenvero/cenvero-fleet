// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Views;

/// <summary>The files of this PC and of all servers, and the folders that Fleet keeps the same.</summary>
public sealed partial class FilesPage : UserControl, IPlace
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly CancellationTokenSource never = new();
    private FilesView? view;
    private SyncsView? syncs;
    /// <summary>The folders that are kept the same are shown instead of the files.</summary>
    private bool isSame;

    public FrameworkElement? Details => isSame ? syncs?.Details : null;
    public bool HasDetails => isSame && syncs?.HasDetails == true;
    public void LetGo() => syncs?.LetGo();
    public bool Land() => !isSame && view?.Land() == true;

    /// <summary>For the test and the pictures.</summary>
    internal FilesView View => view!;

    /// <summary>Shows the folders that are kept the same, or the files again.</summary>
    internal void Same(bool now)
    {
        if (view is null || now == isSame || now && !main.Model.Has("syncs")) return;
        isSame = now;
        if (now)
        {
            syncs ??= new();
            syncs.Come(null, isNew: false);
        }
        else syncs?.Leave();
        view.Instead(now ? syncs : null);
        main.Relate();
    }

    private static FolderSpot Spot(FilesPanel panel) => new(panel.Server, panel.Folder);

    internal void Compare()
    {
        if (view?.Panels is not { First: { IsTop: false } one, Second: { IsTop: false } other }) return;
        if (Spot(one) == Spot(other)) { main.Model.Notice = new("Both sides show the same folder"); return; }
        _ = main.Present(new CompareDialog(Spot(one), Spot(other)));
    }

    /// <summary>With a folder of this PC beside one of a server these two, otherwise one fills in which.</summary>
    internal void Keep()
    {
        if (view?.Panels is { First: { IsTop: false } one, Second: { IsTop: false } other } && one.Server.Length == 0 != (other.Server.Length == 0))
        {
            var (here, there) = one.Server.Length == 0 ? (Spot(one), Spot(other)) : (Spot(other), Spot(one));
            _ = main.Present(new SyncDialog(here.Path, there.Server, there.Path, isFromHere: one.Server.Length == 0));
            return;
        }
        if (view?.Panels.Active is { IsTop: false } now) _ = main.Present(now.Server.Length == 0 ? new SyncDialog(now.Folder) : new SyncDialog("", now.Server, now.Folder, isFromHere: false));
        else _ = main.Present(new SyncDialog());
    }

    public void Come(object? what, bool isNew)
    {
        if (view is null)
        {
            view = new(what as string ?? "", never.Token, what is string ? null : "", hasTree: true);
            view.Same += () => Same(true);
            view.Files += () => Same(false);
            Content = view;
            main.Model.PropertyChanged += (_, args) => { if (args.PropertyName is nameof(AppModel.Hello)) Offer(); };
            Offer();
            return;
        }
        // Whoever wants to see a server's files does not want the folders that are kept the same.
        if (what is string { Length: > 0 } wanted) { Same(false); if (view.Panels.Active.Heads != wanted) view.Panels.Active.Go(wanted, null); else view.Come(); }
        else if (isSame) syncs?.Come(null, isNew: false);
        else view.Come();
    }

    /// <summary>What both folders can be used for together, as far as this Fleet knows it.</summary>
    private void Offer()
    {
        view!.Compares = main.Model.Has("copies") ? Compare : null;
        view.Keeps = main.Model.Has("syncs") ? Keep : null;
    }

    public void Leave() { if (isSame) syncs?.Leave(); }

    /// <summary>The files of two servers beside each other. A folder that is open already stays where it is.</summary>
    internal void Beside(string first, string second)
    {
        if (view is null) return;
        Same(false);
        if (view.Panels.First.Heads != first) view.Panels.First.Go(first, null);
        if (view.Panels.Second?.Heads != second) view.Beside(second, null);
    }

    /// <summary>For the pictures and the test: a place on one of the sides.</summary>
    internal void Put(string server, bool isLeft) { if (isLeft) view!.Panels.First.Go(server, null); else view!.Beside(server, null); }
}
