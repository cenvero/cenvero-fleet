// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>One of several lists that share a page.</summary>
public interface IPart : IPlace
{
    /// <summary>What can be made there, as the words of its button.</summary>
    string? New => null;
    void Make() { }
}

/// <summary>A list of one of the features with its details beside it. It is made anew when its feature has news.</summary>
public abstract partial class FeaturePart : UserControl, IPart, IDrawn
{
    private readonly FreePane pane;
    private readonly string[] topics;
    /// <summary>What is filled in beside the list instead of the details.</summary>
    private UIElement? making;
    private bool isStale;

    protected FeaturePart(string called, Columns columns, params string[] topics)
    {
        this.topics = topics;
        pane = new(ShowPane);
        Sheet = new() { Called = called, Columns = columns };
        Sheet.Picks += () =>
        {
            if (Sheet.Picked is not null) making = null;
            pane.Show();
            MadeChanged?.Invoke();
        };
        Content = Sheet;
    }

    protected MainWindow Main { get; } = MainWindow.Current;
    protected AppModel Model => Main.Model;
    protected FeatureModel Features => Main.Model.Features;
    protected Sheet Sheet { get; }
    protected bool IsShown { get; private set; }

    public FrameworkElement Details => pane;
    public virtual string? New => null;
    public bool IsMaking => making is not null;
    /// <summary>A form was opened or closed beside the list.</summary>
    public event Action? MadeChanged;
    public virtual bool Land() => Sheet.Enter();

    public virtual void Come(object? what, bool isNew)
    {
        IsShown = true;
        Features.PropertyChanged += Changed;
        Model.PropertyChanged += ModelChanged;
        Show();
        Sheet.Picked ??= making is null ? First : null;
        if (isStale) pane.Redraw(); else pane.Show();
        isStale = false;
    }

    public virtual void Leave()
    {
        IsShown = false;
        Features.PropertyChanged -= Changed;
        Model.PropertyChanged -= ModelChanged;
    }

    public virtual void Redraw()
    {
        Show();
        // What nobody sees now gets its colors when somebody does.
        if (IsShown) pane.Redraw(); else isStale = true;
    }
    private void Changed(object? sender, PropertyChangedEventArgs args) { if (topics.Contains(args.PropertyName)) Refresh(); }
    // Times are said as "3 h", so they grow with every reading.
    private void ModelChanged(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName is nameof(AppModel.ReadingsAt)) Refresh(); }

    protected void Refresh()
    {
        Show();
        if (making is null) Sheet.Picked ??= First;
        pane.Show();
    }

    /// <summary>What is picked when nobody has picked something.</summary>
    protected virtual string? First => null;
    /// <summary>The lines of the list.</summary>
    protected abstract void Show();
    /// <summary>What there is to say about the picked line: what it is, a print of all that is said, and the parts.</summary>
    protected abstract (string Subject, string Print, Func<IEnumerable<UIElement?>> Make) About(string? picked);

    private void ShowPane()
    {
        if (making is { } form) { pane.Say("new", $"new {form.GetHashCode()}", () => [form]); return; }
        var (subject, print, make) = About(Sheet.Picked);
        pane.Say(subject, print, make);
    }
    protected void ShowDetails() => pane.Show();

    public virtual void Make() { }

    /// <summary>Shows a form beside the list until it is closed.</summary>
    protected void Fill(UIElement form)
    {
        making = form;
        Sheet.Picked = null;
        pane.Show();
        Main.ShowSide();
        MadeChanged?.Invoke();
    }

    /// <summary>The form is not needed any more; what it has made is picked.</summary>
    protected void Close(string? pick = null)
    {
        if (making is null) return;
        making = null;
        Show();
        Sheet.Picked = pick ?? First;
        pane.Show();
        MadeChanged?.Invoke();
    }
}

/// <summary>A page of several lists, each behind a word at the top.</summary>
public abstract partial class TabsPage : UserControl, IPlace
{
    /// <summary>A list, the feature the daemon has to offer for it, and how much there is in it.</summary>
    protected sealed record Tab(string Id, string Title, Func<bool> IsThere, Func<int> Count, Func<UserControl> Make);

    private readonly MainWindow main = MainWindow.Current;
    private readonly IReadOnlyList<Tab> all;
    private readonly Dictionary<string, UserControl> made = [];
    private readonly Dictionary<string, int> drawn = [];
    private readonly SelectorBar bar = new() { Padding = new Thickness(0), Margin = new Thickness(4, 0, 0, -1), VerticalAlignment = VerticalAlignment.Bottom };
    private readonly ContentControl acts = new() { IsTabStop = false, VerticalAlignment = VerticalAlignment.Center, Margin = new Thickness(0, 0, 12, 0) };
    private readonly Border top;
    private readonly Grid room = new();
    private readonly ContentControl side = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private string chosen = "", offered = "";
    private bool filling;

    protected TabsPage(string called, params IReadOnlyList<Tab> tabs)
    {
        all = tabs;
        AutomationProperties.SetName(bar, called);
        Motion.Follow(bar);
        bar.SelectionChanged += (_, _) => { if (!filling && bar.SelectedItem?.Tag is string id) Choose(id); };
        Grid.SetColumn(acts, 1);
        top = new Border { BorderThickness = new Thickness(0, 0, 0, 1), Height = 40, Child = new Grid { ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { bar, acts } } };
        Grid.SetRow(room, 1);
        Content = new Grid { RowDefinitions = { new RowDefinition { Height = GridLength.Auto }, new RowDefinition() }, Children = { top, room } };
        Loaded += (_, _) => Line();
        ActualThemeChanged += (_, _) => Line();
    }

    private void Line() => top.BorderBrush = Paint.Brush("Line");

    public FrameworkElement Details => side;
    /// <summary>The list that is shown.</summary>
    internal UserControl? Now => made.GetValueOrDefault(chosen);
    internal string Chosen => chosen;
    /// <summary>Into the list, or to its word at the top while there is nothing in it.</summary>
    public bool Land() => Now is IPlace now && now.Land() || top.Visibility == Visibility.Visible && bar.SelectedItem?.Focus(FocusState.Programmatic) == true;

    public void Come(object? what, bool isNew)
    {
        main.Model.PropertyChanged += Changed;
        main.Model.Features.PropertyChanged += Changed;
        Offer();
        var wanted = isNew && what is string id && all.Any(t => t.Id == id && t.IsThere()) ? id : chosen;
        if (Now is IPlace now && wanted == chosen) now.Come(null, isNew: false); else Choose(wanted);
    }

    public void Leave()
    {
        main.Model.PropertyChanged -= Changed;
        main.Model.Features.PropertyChanged -= Changed;
        (Now as IPlace)?.Leave();
    }

    private void Changed(object? sender, PropertyChangedEventArgs args) => Offer();

    /// <summary>The words at the top, with how much there is behind each.</summary>
    private void Offer()
    {
        List<Tab> there = [.. all.Where(t => t.IsThere())];
        var now = string.Join('|', there.Select(t => $"{t.Id}{t.Count()}"));
        if (now == offered) return;
        offered = now;
        filling = true;
        if (!bar.Items.Select(i => i.Tag).SequenceEqual(there.Select(t => (object)t.Id)))
        {
            bar.Items.Clear();
            // The bar rounds its corners, which would cut the line below the first word.
            foreach (var (at, tab) in there.Index()) bar.Items.Add(new SelectorBarItem { Tag = tab.Id, Style = Paint.Style("WordItem"), IsSelected = tab.Id == chosen, Margin = new Thickness(at == 0 ? 16 : 0, 0, 22, 0) });
        }
        foreach (var (item, tab) in bar.Items.Zip(there))
        {
            item.Text = tab.Count() is > 0 and var count ? $"{tab.Title}  {count}" : tab.Title;
            AutomationProperties.SetName(item, item.Text);
        }
        filling = false;
        // With a single list there is nothing to choose.
        top.Visibility = there.Count > 1 ? Visibility.Visible : Visibility.Collapsed;
        if (there.Count > 0 && !there.Any(t => t.Id == chosen) && IsLoaded) Choose(there[0].Id);
    }

    public void Choose(string id)
    {
        if (all.FirstOrDefault(t => t.Id == id) is not { } tab || !tab.IsThere()) tab = all.FirstOrDefault(t => t.IsThere())!;
        if (tab is null || tab.Id == chosen && Now is not null) return;
        if (Now is { } old) { ((IPlace)old).Leave(); old.Visibility = Visibility.Collapsed; }
        chosen = tab.Id;
        filling = true;
        bar.SelectedItem = bar.Items.FirstOrDefault(i => (string)i.Tag == chosen);
        filling = false;
        if (!made.TryGetValue(chosen, out var now))
        {
            made[chosen] = now = tab.Make();
            drawn[chosen] = main.Drawing;
            room.Children.Add(now);
            if (now is FeaturePart part) part.MadeChanged += () => { if (Now == part) ShowActs(); };
        }
        now.Visibility = Visibility.Visible;
        ((IPlace)now).Come(null, isNew: false);
        side.Content = ((IPlace)now).Details;
        // What was not in the window has missed a change of the colors.
        if (drawn[chosen] != main.Drawing && side.Content is DependencyObject details) Paint.Redraw(details);
        drawn[chosen] = main.Drawing;
        ShowActs();
        if (IsLoaded) Motion.Enter(now, 0, 0, Motion.Page);
    }

    private void ShowActs()
    {
        var part = Now as IPart;
        acts.Content = part?.New is { } title && Now is not FeaturePart { IsMaking: true } ? Pane.Act(title, null, part.Make) : null;
    }
}
