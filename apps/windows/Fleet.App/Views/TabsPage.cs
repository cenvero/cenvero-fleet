// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>A page on which something can be made.</summary>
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
        // Set for each kind of page, and never by what is in one.
        if (Purpose is null) { Content = Sheet; return; }
        Grid.SetRow(Sheet, 1);
        Content = new Grid { RowDefinitions = { new RowDefinition { Height = GridLength.Auto }, new RowDefinition() }, Children = { intro, Sheet } };
        MadeChanged += ShowIntro;
        ShowIntro();
    }

    /// <summary>What the page is for, in a sentence above its list.</summary>
    protected virtual string? Purpose => null;
    private readonly ContentControl intro = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private bool offers;

    private void ShowIntro()
    {
        if (Purpose is null) return;
        offers = CanMake;
        intro.Content = Bars.Intro(Purpose, New is { } title && offers && !IsMaking ? [Pane.Act(title, null, Make)] : []);
    }

    /// <summary>Whether it can be made now.</summary>
    protected virtual bool CanMake => true;

    protected MainWindow Main { get; } = MainWindow.Current;
    protected AppModel Model => Main.Model;
    protected FeatureModel Features => Main.Model.Features;
    protected Sheet Sheet { get; }
    protected bool IsShown { get; private set; }

    public FrameworkElement Details => pane;
    public virtual string? New => null;
    public bool IsMaking => making is not null;
    public virtual bool HasDetails => making is not null || Sheet.Picked is not null;
    public void LetGo() { if (making is not null) Close(); else { Sheet.Picked = null; pane.Show(); } }
    /// <summary>A form was opened or closed beside the list.</summary>
    public event Action? MadeChanged;
    public virtual bool Land() => Sheet.Enter();

    public virtual void Come(object? what, bool isNew)
    {
        IsShown = true;
        Features.PropertyChanged += Changed;
        Model.PropertyChanged += ModelChanged;
        // What was picked belongs to the last visit.
        if (isNew) Sheet.Picked = null;
        Show();
        if (offers != CanMake) ShowIntro();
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
        ShowIntro();
        // What nobody sees now gets its colors when somebody does.
        if (IsShown) pane.Redraw(); else isStale = true;
    }
    private void Changed(object? sender, PropertyChangedEventArgs args) { if (topics.Contains(args.PropertyName)) Refresh(); }
    // Times are said as "3 h", so they grow with every reading.
    private void ModelChanged(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName is nameof(AppModel.ReadingsAt)) Refresh(); }

    protected void Refresh()
    {
        Show();
        if (offers != CanMake) ShowIntro();
        pane.Show();
    }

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
        Sheet.Picked = pick;
        pane.Show();
        MadeChanged?.Invoke();
    }
}

/// <summary>A page in several parts, each behind a word at the top.</summary>
public abstract partial class TabsPage : UserControl, IPlace
{
    /// <summary>A part, and whether the daemon offers it.</summary>
    protected sealed record Tab(string Id, string Title, Func<bool> IsThere, Func<UserControl> Make);

    private readonly MainWindow main = MainWindow.Current;
    private readonly IReadOnlyList<Tab> all;
    private readonly Dictionary<string, UserControl> made = [];
    private readonly Dictionary<string, int> drawn = [];
    private readonly SelectorBar bar = new() { Padding = new Thickness(0), Margin = new Thickness(4, 0, 0, -1), VerticalAlignment = VerticalAlignment.Bottom };
    private readonly Border top;
    private readonly Grid room = new();
    private string chosen = "";
    private bool filling;

    protected TabsPage(string called, params IReadOnlyList<Tab> tabs)
    {
        all = tabs;
        AutomationProperties.SetName(bar, called);
        Motion.Follow(bar);
        bar.SelectionChanged += (_, _) => { if (!filling && bar.SelectedItem?.Tag is string id) Choose(id); };
        top = new Border { BorderThickness = new Thickness(0, 0, 0, 1), Height = 40, Child = bar };
        Grid.SetRow(room, 1);
        Content = new Grid { RowDefinitions = { new RowDefinition { Height = GridLength.Auto }, new RowDefinition() }, Children = { top, room } };
        Loaded += (_, _) => Line();
        ActualThemeChanged += (_, _) => Line();
    }

    private void Line() => top.BorderBrush = Paint.Brush("Line");

    /// <summary>The part that is shown.</summary>
    internal UserControl? Now => made.GetValueOrDefault(chosen);
    internal string Chosen => chosen;
    /// <summary>Into the part, or to its word at the top while there is nothing in it.</summary>
    public bool Land() => Now is IPlace now && now.Land() || bar.SelectedItem?.Focus(FocusState.Programmatic) == true;

    public void Come(object? what, bool isNew)
    {
        main.Model.PropertyChanged += Changed;
        Offer();
        var wanted = isNew && what is string id && all.Any(t => t.Id == id && t.IsThere()) ? id : chosen;
        if (Now is IPlace now && wanted == chosen) now.Come(null, isNew); else Choose(wanted);
    }

    public void Leave()
    {
        main.Model.PropertyChanged -= Changed;
        (Now as IPlace)?.Leave();
    }

    private void Changed(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName is nameof(AppModel.Hello)) Offer(); }

    /// <summary>The words at the top.</summary>
    private void Offer()
    {
        List<Tab> there = [.. all.Where(t => t.IsThere())];
        if (bar.Items.Select(i => i.Tag).SequenceEqual(there.Select(t => (object)t.Id))) return;
        filling = true;
        bar.Items.Clear();
        // The bar rounds its corners, which would cut the line below the first word.
        foreach (var (at, tab) in there.Index()) bar.Items.Add(new SelectorBarItem { Tag = tab.Id, Text = tab.Title, Style = Paint.Style("WordItem"), IsSelected = tab.Id == chosen, Margin = new Thickness(at == 0 ? 16 : 0, 0, 22, 0) });
        filling = false;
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
            room.Children.Add(now);
        }
        // What was not in the window has missed a change of the colors.
        else if (drawn[chosen] != main.Drawing) Paint.Redraw(now);
        drawn[chosen] = main.Drawing;
        now.Visibility = Visibility.Visible;
        ((IPlace)now).Come(null, isNew: false);
        if (IsLoaded) Motion.Enter(now, 0, 0, Motion.Page);
    }
}
